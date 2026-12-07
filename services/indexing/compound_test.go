package indexing_test

import (
	"context"
	"sort"
	"time"

	actions_proto "www.velocidex.com/golang/velociraptor/actions/proto"
	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
	"www.velocidex.com/golang/velociraptor/services"
	"www.velocidex.com/golang/velociraptor/utils"
	vql_subsystem "www.velocidex.com/golang/velociraptor/vql"
	"www.velocidex.com/golang/velociraptor/vtesting/assert"
)

const (
	// Clients used by the compound search tests.
	dcClient       = "C.aaaa000000000001"
	workstation1   = "C.aaaa000000000002"
	workstation2   = "C.aaaa000000000003"
	linuxServer    = "C.aaaa000000000004"
	staleMacClient = "C.aaaa000000000005"
)

// Add clients that have a hostname, operating system, version and
// labels to the index.
func (self *TestSuite) populateCompoundSearchClients() {
	client_info_manager, err := services.GetClientInfoManager(self.ConfigObj)
	assert.NoError(self.T(), err)

	labeler := services.GetLabeler(self.ConfigObj)
	now := utils.GetTime().Now()

	for _, client := range []struct {
		client_id string
		hostname  string
		system    string
		version   string
		ip        string
		last_seen time.Duration
		enrolled  time.Duration
		labels    []string
	}{
		{dcClient, "DC01", "windows", "0.75.3", "10.0.0.1:1234",
			time.Minute, 100 * 24 * time.Hour,
			[]string{"Servers", "DomainControllers"}},

		{workstation1, "DESKTOP-ALPHA", "windows", "0.74.1", "10.0.1.5:1234",
			2 * time.Hour, 50 * 24 * time.Hour,
			[]string{"Workstations"}},

		{workstation2, "DESKTOP-BETA", "windows", "0.75.3", "10.0.1.6:1234",
			time.Minute, 24 * time.Hour,
			[]string{"Workstations", "Quarantine"}},

		{linuxServer, "web01", "linux", "0.75.3", "192.168.1.10:1234",
			time.Minute, 100 * 24 * time.Hour,
			[]string{"Servers"}},

		{staleMacClient, "macbook", "darwin", "0.72.0", "192.168.1.20:1234",
			60 * 24 * time.Hour, 200 * 24 * time.Hour, nil},
	} {
		err := client_info_manager.Set(self.Ctx, &services.ClientInfo{
			ClientInfo: &actions_proto.ClientInfo{
				ClientId:      client.client_id,
				Hostname:      client.hostname,
				System:        client.system,
				ClientVersion: client.version,
				IpAddress:     client.ip,

				// Ping is in microseconds but FirstSeenAt is in seconds.
				Ping: uint64(now.Add(-client.last_seen).UnixNano() / 1000),
				FirstSeenAt: uint64(
					now.Add(-client.enrolled).Unix()),
			}})
		assert.NoError(self.T(), err)

		for _, label := range client.labels {
			err = labeler.SetClientLabel(
				self.Ctx, self.ConfigObj, client.client_id, label)
			assert.NoError(self.T(), err)
		}
	}

	indexer, err := services.GetIndexer(self.ConfigObj)
	assert.NoError(self.T(), err)

	err = indexer.RebuildIndex(self.Ctx, self.ConfigObj)
	assert.NoError(self.T(), err)
}

func (self *TestSuite) searchClientIds(search_term string) []string {
	indexer, err := services.GetIndexer(self.ConfigObj)
	assert.NoError(self.T(), err)

	ctx, cancel := context.WithCancel(self.Ctx)
	defer cancel()

	scope := vql_subsystem.MakeScope()
	search_chan, err := indexer.SearchClientsChan(
		ctx, scope, self.ConfigObj, search_term, "admin")
	assert.NoError(self.T(), err, search_term)

	result := []string{}
	for hit := range search_chan {
		result = append(result, hit.ClientId)
	}

	sort.Strings(result)
	return result
}

func (self *TestSuite) TestCompoundSearch() {
	self.populateCompoundSearchClients()

	for _, testcase := range []struct {
		query    string
		expected []string
	}{
		// AND between two indexed terms.
		{"label:Servers AND label:DomainControllers",
			[]string{dcClient}},

		// Indexed terms with attribute filters.
		{"label:Servers AND os:windows", []string{dcClient}},
		{"label:Servers AND os:linux", []string{linuxServer}},
		{"os:windows AND label:Workstations",
			[]string{workstation1, workstation2}},

		// Negation
		{"label:Workstations AND NOT label:Quarantine",
			[]string{workstation1}},
		{"os:windows AND NOT label:Workstations", []string{dcClient}},
		{"label:Servers AND NOT os:windows", []string{linuxServer}},

		// OR, with AND binding tighter. Hits are not repeated.
		{"label:DomainControllers OR label:Quarantine",
			[]string{dcClient, workstation2}},
		{"label:Servers OR label:DomainControllers",
			[]string{dcClient, linuxServer}},
		{"label:Servers AND os:linux OR host:desktop*",
			[]string{workstation1, workstation2, linuxServer}},

		// Wildcards work the same as in simple searches.
		{"host:desktop* AND NOT host:*beta",
			[]string{workstation1}},
		{"desktop* AND label:Quarantine", []string{workstation2}},

		// Attribute filters on their own.
		{"os:darwin", []string{staleMacClient}},
		{"os:win*",
			[]string{dcClient, workstation1, workstation2}},
		{"version:0.75.*",
			[]string{dcClient, workstation2, linuxServer}},
		{"version:<0.75.0",
			[]string{workstation1, staleMacClient}},
		{"version:>=0.75.3 AND os:windows",
			[]string{dcClient, workstation2}},

		// Clients active in the last hour.
		{"last_seen:<1h AND host:*",
			[]string{dcClient, workstation2, linuxServer}},

		// Stale clients.
		{"last_seen:>30d AND host:*", []string{staleMacClient}},
		{"os:windows AND last_seen:>1h", []string{workstation1}},

		// Clients that never connected are also stale.
		{"last_seen:>30d AND label:MyLabel",
			[]string{"C.0030300030303002"}},

		// Recently enrolled clients
		{"first_seen:<7d AND host:*", []string{workstation2}},

		// Other single term searches may be combined.
		{"ip:10.0.1.* AND NOT label:Quarantine",
			[]string{workstation1}},
		{"label:none AND os:darwin", []string{staleMacClient}},
		{"all AND os:linux", []string{linuxServer}},
		{dcClient + " OR " + linuxServer,
			[]string{dcClient, linuxServer}},

		// No hits
		{"label:Servers AND os:darwin", []string{}},
	} {
		expected := append([]string{}, testcase.expected...)
		sort.Strings(expected)

		assert.Equal(self.T(), expected,
			self.searchClientIds(testcase.query), testcase.query)
	}

	// Invalid queries are reported.
	indexer, err := services.GetIndexer(self.ConfigObj)
	assert.NoError(self.T(), err)

	scope := vql_subsystem.MakeScope()
	for _, invalid_query := range []string{
		"label:Servers AND",
		"last_seen:yesterday",
		"label:Servers AND nosuchverb:foo",
		"os:windows AND version:",
	} {
		_, err := indexer.SearchClientsChan(
			self.Ctx, scope, self.ConfigObj, invalid_query, "admin")
		assert.Error(self.T(), err, invalid_query)
	}
}

func (self *TestSuite) TestCompoundSearchPaging() {
	self.populateCompoundSearchClients()

	indexer, err := services.GetIndexer(self.ConfigObj)
	assert.NoError(self.T(), err)

	hostnames := func(response *api_proto.SearchClientsResponse) []string {
		result := []string{}
		for _, item := range response.Items {
			result = append(result, item.OsInfo.Hostname)
		}
		return result
	}

	// Sorted results are paged after sorting.
	response, err := indexer.SearchClients(self.Ctx, self.ConfigObj,
		&api_proto.SearchClientsRequest{
			Query: "os:windows AND NOT label:Quarantine",
			Sort:  api_proto.SearchClientsRequest_SORT_UP,
		}, "admin")
	assert.NoError(self.T(), err)
	assert.Equal(self.T(), uint64(2), response.Total)
	assert.Equal(self.T(), []string{"DC01", "DESKTOP-ALPHA"},
		hostnames(response))

	response, err = indexer.SearchClients(self.Ctx, self.ConfigObj,
		&api_proto.SearchClientsRequest{
			Query:  "os:windows",
			Sort:   api_proto.SearchClientsRequest_SORT_DOWN,
			Offset: 1,
			Limit:  1,
		}, "admin")
	assert.NoError(self.T(), err)
	assert.Equal(self.T(), uint64(3), response.Total)
	assert.Equal(self.T(), []string{"DESKTOP-ALPHA"}, hostnames(response))

	// Unsorted results report the total number of hits but only
	// return the requested page.
	response, err = indexer.SearchClients(self.Ctx, self.ConfigObj,
		&api_proto.SearchClientsRequest{
			Query:  "os:windows",
			Offset: 1,
			Limit:  1,
		}, "admin")
	assert.NoError(self.T(), err)
	assert.Equal(self.T(), uint64(3), response.Total)
	assert.Equal(self.T(), 1, len(response.Items))

	response, err = indexer.SearchClients(self.Ctx, self.ConfigObj,
		&api_proto.SearchClientsRequest{
			Query:  "os:windows",
			Offset: 10,
		}, "admin")
	assert.NoError(self.T(), err)
	assert.Equal(self.T(), uint64(3), response.Total)
	assert.Equal(self.T(), 0, len(response.Items))

	// Only show the clients that are online.
	response, err = indexer.SearchClients(self.Ctx, self.ConfigObj,
		&api_proto.SearchClientsRequest{
			Query:  "os:windows AND label:Workstations",
			Filter: api_proto.SearchClientsRequest_ONLINE,
			Sort:   api_proto.SearchClientsRequest_SORT_UP,
		}, "admin")
	assert.NoError(self.T(), err)
	assert.Equal(self.T(), []string{"DESKTOP-BETA"}, hostnames(response))

	// Invalid queries are reported to the caller.
	_, err = indexer.SearchClients(self.Ctx, self.ConfigObj,
		&api_proto.SearchClientsRequest{
			Query: "os:windows AND",
		}, "admin")
	assert.Error(self.T(), err)
}

// The suggestion box completes the last term of a compound query.
func (self *TestSuite) TestCompoundSearchCompletion() {
	self.populateCompoundSearchClients()

	indexer, err := services.GetIndexer(self.ConfigObj)
	assert.NoError(self.T(), err)

	for _, testcase := range []struct {
		query    string
		expected []string
	}{
		{"os:windows AND label:work",
			[]string{"os:windows AND label:workstations"}},
		{"label:servers AND NOT host:DESKTOP-A",
			[]string{"label:servers AND NOT host:DESKTOP-ALPHA"}},
		{"label:servers AND os:w",
			[]string{"label:servers AND os:windows"}},
		{"os:l", []string{"os:linux"}},

		// Nothing to suggest but not an error.
		{"label:servers AND last_seen:", nil},
	} {
		response, err := indexer.SearchClients(self.Ctx, self.ConfigObj,
			&api_proto.SearchClientsRequest{
				Query:    testcase.query,
				Limit:    10,
				NameOnly: true,
			}, "admin")
		assert.NoError(self.T(), err, testcase.query)
		assert.Equal(self.T(), testcase.expected,
			response.Names, testcase.query)
	}
}
