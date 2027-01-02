package indexing_test

import (
	"context"
	"sort"
	"strings"

	actions_proto "www.velocidex.com/golang/velociraptor/actions/proto"
	api_proto "www.velocidex.com/golang/velociraptor/api/proto"

	"github.com/Velocidex/ordereddict"
	"www.velocidex.com/golang/velociraptor/json"
	"www.velocidex.com/golang/velociraptor/services"
	vql_subsystem "www.velocidex.com/golang/velociraptor/vql"
	"www.velocidex.com/golang/velociraptor/vtesting/assert"
	"www.velocidex.com/golang/velociraptor/vtesting/goldie"
)

func (self *TestSuite) TestWildCardSearch() {
	indexer, err := services.GetIndexer(self.ConfigObj)
	assert.NoError(self.T(), err)

	// Read all clients.
	results := ordereddict.NewDict()
	for _, search_term := range []string{
		"client:C.023030003030*2",
		"client:*.023030003030*2",
		"client:*30003030*2",
		"client:C.02303*2",

		// Regex based searches
		"client:C./023.+13.+/",

		"label:*",

		// With no search term it means match all
		"label:",
	} {
		ctx := context.Background()
		scope := vql_subsystem.MakeScope()
		searched_clients := []string{}
		search_chan, err := indexer.SearchClientsChan(
			ctx, scope, self.ConfigObj, search_term, "")
		assert.NoError(self.T(), err)

		for hit := range search_chan {
			if hit != nil {
				searched_clients = append(searched_clients, hit.ClientId)
			}
		}
		results.Set(search_term, searched_clients)
	}

	goldie.Assert(self.T(), "TestWildCardSearch",
		json.MustMarshalIndent(results))
}

func (self *TestSuite) TestPrefixSearch() {
	indexer, err := services.GetIndexer(self.ConfigObj)
	assert.NoError(self.T(), err)

	// Read all clients.
	prefix := "C.0230300330"
	ctx := context.Background()
	searched_clients := []string{}
	for hit := range indexer.SearchIndexWithPrefix(ctx, self.ConfigObj, prefix) {
		if hit != nil {
			client_id := hit.Entity
			searched_clients = append(searched_clients, client_id)
		}
	}

	prefixed_clients := []string{}
	for _, client_id := range self.clients {
		if strings.HasPrefix(client_id, prefix) {
			prefixed_clients = append(prefixed_clients, client_id)
		}
	}
	assert.Equal(self.T(), prefixed_clients, searched_clients)
}

// A bare search term matches clients by hostname and by label. A
// client matching both ways must be returned once and counted once
// in the total, and paging must be over the distinct clients.
func (self *TestSuite) TestBareSearchCountsEachClientOnce() {
	client_info_manager, err := services.GetClientInfoManager(self.ConfigObj)
	assert.NoError(self.T(), err)

	labeler := services.GetLabeler(self.ConfigObj)

	// Two clients match "fin" by hostname and all five match it by
	// their Finance label.
	for _, client := range []struct {
		client_id string
		hostname  string
	}{
		{"C.bbbb000000000001", "fin-ws-07"},
		{"C.bbbb000000000002", "FIN-WS-08"},
		{"C.bbbb000000000003", "db-tokyo-02"},
		{"C.bbbb000000000004", "fleet-003"},
		{"C.bbbb000000000005", "laptop-01"},
	} {
		err := client_info_manager.Set(self.Ctx, &services.ClientInfo{
			ClientInfo: &actions_proto.ClientInfo{
				ClientId: client.client_id,
				Hostname: client.hostname,
			}})
		assert.NoError(self.T(), err)

		err = labeler.SetClientLabel(
			self.Ctx, self.ConfigObj, client.client_id, "Finance")
		assert.NoError(self.T(), err)
	}

	indexer, err := services.GetIndexer(self.ConfigObj)
	assert.NoError(self.T(), err)

	err = indexer.RebuildIndex(self.Ctx, self.ConfigObj)
	assert.NoError(self.T(), err)

	search := func(request *api_proto.SearchClientsRequest) (
		*api_proto.SearchClientsResponse, []string) {

		response, err := indexer.SearchClients(
			self.Ctx, self.ConfigObj, request, "admin")
		assert.NoError(self.T(), err)

		hostnames := []string{}
		for _, item := range response.Items {
			hostnames = append(hostnames, item.OsInfo.Hostname)
		}
		return response, hostnames
	}

	// The prefixed searches each count their own matches.
	response, _ := search(&api_proto.SearchClientsRequest{
		Query: "host:fin",
		Limit: 50,
	})
	assert.Equal(self.T(), uint64(2), response.Total)

	response, _ = search(&api_proto.SearchClientsRequest{
		Query: "label:fin",
		Limit: 50,
	})
	assert.Equal(self.T(), uint64(5), response.Total)

	// The bare search returns the five distinct clients, not the
	// sum of the two searches above.
	response, hostnames := search(&api_proto.SearchClientsRequest{
		Query: "fin",
		Limit: 50,
	})
	assert.Equal(self.T(), uint64(5), response.Total)
	sort.Strings(hostnames)
	assert.Equal(self.T(), []string{
		"FIN-WS-08", "db-tokyo-02", "fin-ws-07", "fleet-003",
		"laptop-01",
	}, hostnames)

	// Paging is over the distinct clients and the total stays the
	// distinct count on every page, including past the end.
	for _, testcase := range []struct {
		offset   uint64
		expected int
	}{
		{0, 2},
		{2, 2},
		{4, 1},
		{5, 0},
	} {
		response, hostnames = search(&api_proto.SearchClientsRequest{
			Query:  "fin",
			Offset: testcase.offset,
			Limit:  2,
		})
		assert.Equal(self.T(), uint64(5), response.Total)
		assert.Equal(self.T(), testcase.expected, len(hostnames))
	}

	// Sorted bare searches count each client once too.
	response, hostnames = search(&api_proto.SearchClientsRequest{
		Query:  "fin",
		Offset: 1,
		Limit:  2,
		Sort:   api_proto.SearchClientsRequest_SORT_UP,
	})
	assert.Equal(self.T(), uint64(5), response.Total)
	assert.Equal(self.T(), []string{"db-tokyo-02", "fin-ws-07"},
		hostnames)
}
