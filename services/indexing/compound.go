package indexing

// Evaluate compound client search queries. See query.go for a
// description of the query syntax.
//
// A compound query is an OR of groups, each group being an AND of
// terms. For each group we enumerate candidate clients using one of
// the terms that can be served from the search index (the driver)
// and then check the remaining terms against each candidate. When a
// group has no suitable term we fall back to enumerating all
// clients.

import (
	"context"
	"errors"
	"sort"
	"strings"

	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
	"www.velocidex.com/golang/velociraptor/datastore"
	"www.velocidex.com/golang/velociraptor/paths"
	"www.velocidex.com/golang/velociraptor/utils"
	vql_subsystem "www.velocidex.com/golang/velociraptor/vql"
	"www.velocidex.com/golang/vfilter"
)

type clientMatcher func(client *api_proto.ApiClient) bool

// A group of terms that must all match.
type compiledGroup struct {
	// A single term query used to enumerate the candidates.
	driver string

	// The other terms in the group.
	matchers []clientMatcher
}

func (self *compiledGroup) Match(client *api_proto.ApiClient) bool {
	for _, matcher := range self.matchers {
		if !matcher(client) {
			return false
		}
	}
	return true
}

func getCustomVerbs(config_obj *config_proto.Config) []string {
	if config_obj.Defaults != nil {
		return config_obj.Defaults.IndexedClientMetadata
	}
	return nil
}

// Can this term be used to enumerate the candidate clients?
func isDriverTerm(term queryTerm, custom_verbs []string) bool {
	if term.Negated {
		return false
	}

	switch term.Operator {
	case "label":
		return term.Value != "none"

	case "", "host", "mac", "client", "recent":
		return true
	}

	return utils.InString(custom_verbs, term.Operator)
}

func (self *Indexer) compileCompoundQuery(
	ctx context.Context,
	scope vfilter.Scope,
	config_obj *config_proto.Config,
	query *compoundQuery,
	principal string) ([]*compiledGroup, error) {

	custom_verbs := getCustomVerbs(config_obj)
	result := make([]*compiledGroup, 0, len(query.Groups))

	for _, terms := range query.Groups {
		group := &compiledGroup{driver: "all"}
		has_driver := false

		for _, term := range terms {
			if !has_driver && isDriverTerm(term, custom_verbs) {
				has_driver = true
				group.driver = term.Raw
				continue
			}

			matcher, err := self.compileTerm(
				ctx, scope, config_obj, term, principal)
			if err != nil {
				return nil, err
			}

			if term.Negated {
				positive := matcher
				matcher = func(client *api_proto.ApiClient) bool {
					return !positive(client)
				}
			}
			group.matchers = append(group.matchers, matcher)
		}

		result = append(result, group)
	}

	return result, nil
}

// Build a matcher for a single term (ignoring negation).
func (self *Indexer) compileTerm(
	ctx context.Context,
	scope vfilter.Scope,
	config_obj *config_proto.Config,
	term queryTerm,
	principal string) (clientMatcher, error) {

	custom_verbs := getCustomVerbs(config_obj)

	if isAttributeOperator(term.Operator, custom_verbs) {
		matcher, err := newAttributeMatcher(
			term.Operator, term.Value, utils.GetTime().Now(),
			func(v, w string) int {
				return utils.CompareVersions("velociraptor", v, w)
			})
		if err != nil {
			return nil, err
		}

		return func(client *api_proto.ApiClient) bool {
			return matcher(getClientAttributes(client))
		}, nil
	}

	switch term.Operator {
	case "all":
		return func(client *api_proto.ApiClient) bool {
			return true
		}, nil

	case "label":
		if term.Value == "none" {
			return func(client *api_proto.ApiClient) bool {
				return len(client.Labels) == 0
			}, nil
		}
		return self.newIndexMatcher(ctx, scope, config_obj, term.Raw), nil

	case "host", "mac":
		return self.newIndexMatcher(ctx, scope, config_obj, term.Raw), nil

	case "":
		// Bare search terms mean hostname
		return self.newIndexMatcher(
			ctx, scope, config_obj, "host:"+term.Value), nil

	case "client":
		return self.newIndexMatcher(ctx, scope, config_obj, term.Value), nil

	case "ip":
		prefix, filter := splitSearchTermIntoPrefixAndFilter(scope, term.Value)
		return func(client *api_proto.ApiClient) bool {
			if !strings.HasPrefix(client.LastIp, prefix) {
				return false
			}
			return filter == nil || filter.MatchString(client.LastIp)
		}, nil

	case "recent":
		recent, err := getRecentClientIds(config_obj, principal)
		if err != nil {
			return nil, err
		}

		return func(client *api_proto.ApiClient) bool {
			return recent[client.ClientId]
		}, nil
	}

	if utils.InString(custom_verbs, term.Operator) {
		return self.newIndexMatcher(ctx, scope, config_obj, term.Raw), nil
	}

	return nil, errors.New("Invalid search operator " + term.Operator)
}

// Match clients against a term in the search index. This has the
// same semantics as a single term search: We collect the client ids
// of all the hits.
func (self *Indexer) newIndexMatcher(
	ctx context.Context,
	scope vfilter.Scope,
	config_obj *config_proto.Config,
	search_term string) clientMatcher {

	prefix, filter := splitSearchTermIntoPrefixAndFilter(scope, search_term)

	hits := make(map[string]bool)
	for hit := range self.SearchIndexWithPrefix(ctx, config_obj, prefix) {
		if hit == nil || len(hit.Term) < len(prefix) {
			continue
		}

		// If the search term is complicated we need to check the
		// filter against the retrieved term.
		if filter != nil && !filter.MatchString(hit.Term[len(prefix):]) {
			continue
		}

		hits[hit.Entity] = true
	}

	return func(client *api_proto.ApiClient) bool {
		return hits[client.ClientId]
	}
}

// The clients recently viewed by the principal.
func getRecentClientIds(
	config_obj *config_proto.Config,
	principal string) (map[string]bool, error) {

	path_manager := &paths.UserPathManager{Name: principal}
	db, err := datastore.GetDB(config_obj)
	if err != nil {
		return nil, err
	}

	children, err := db.ListChildren(config_obj, path_manager.MRUIndex())
	if err != nil {
		return nil, err
	}

	result := make(map[string]bool)
	for _, child := range children {
		result[child.Base()] = true
	}
	return result, nil
}

func getClientAttributes(client *api_proto.ApiClient) *clientAttributes {
	result := &clientAttributes{
		LastSeenAt:  client.LastSeenAt,
		FirstSeenAt: client.FirstSeenAt,
	}

	if client.OsInfo != nil {
		result.System = client.OsInfo.System
	}

	if client.AgentInformation != nil {
		result.Version = client.AgentInformation.Version
	}

	return result
}

func (self *Indexer) searchCompoundChan(
	ctx context.Context,
	scope vfilter.Scope,
	config_obj *config_proto.Config,
	query *compoundQuery,
	principal string) (chan *api_proto.ApiClient, error) {

	groups, err := self.compileCompoundQuery(
		ctx, scope, config_obj, query, principal)
	if err != nil {
		return nil, err
	}

	output_chan := make(chan *api_proto.ApiClient)

	go func() {
		defer close(output_chan)

		// A client may match several groups but should only be
		// reported once.
		seen := make(map[string]bool)

		for _, group := range groups {
			// The driver is always a single term query.
			candidates, err := self.SearchClientsChan(
				ctx, scope, config_obj, group.driver, principal)
			if err != nil {
				scope.Log("SearchClients: %v", err)
				continue
			}

			for api_client := range candidates {
				if api_client == nil || seen[api_client.ClientId] {
					continue
				}

				if !group.Match(api_client) {
					continue
				}
				seen[api_client.ClientId] = true

				select {
				case <-ctx.Done():
					return
				case output_chan <- api_client:
				}
			}
		}
	}()

	return output_chan, nil
}

// Serve a compound query for the paged search API.
func (self *Indexer) searchCompound(
	ctx context.Context,
	config_obj *config_proto.Config,
	in *api_proto.SearchClientsRequest,
	query *compoundQuery,
	principal string,
	limit uint64) (*api_proto.SearchClientsResponse, error) {

	// Stop the search when we return.
	sub_ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	scope := vql_subsystem.MakeScope()
	search_chan, err := self.searchCompoundChan(
		sub_ctx, scope, config_obj, query, principal)
	if err != nil {
		return nil, err
	}

	// Microseconds
	now := uint64(utils.GetTime().Now().UnixNano() / 1000)
	sorted := in.Sort != api_proto.SearchClientsRequest_UNSORTED

	result := &api_proto.SearchClientsResponse{
		SearchTerm: in,
	}

	for api_client := range search_chan {
		// Skip clients that are offline
		if in.Filter == api_proto.SearchClientsRequest_ONLINE &&
			now > api_client.LastSeenAt &&
			now-api_client.LastSeenAt > 1000000*60*15 {
			continue
		}

		result.Total++

		// When sorting we need to see all the hits before we can
		// page them, otherwise only keep the page we need.
		if sorted || (result.Total > in.Offset &&
			uint64(len(result.Items)) < limit) {
			result.Items = append(result.Items, api_client)
		}
	}

	if !sorted {
		return result, nil
	}

	sort.Slice(result.Items, func(x, y int) bool {
		x_hostname := getHostname(result.Items[x])
		y_hostname := getHostname(result.Items[y])
		if in.Sort == api_proto.SearchClientsRequest_SORT_DOWN {
			return x_hostname > y_hostname
		}
		return x_hostname < y_hostname
	})

	if in.Offset >= uint64(len(result.Items)) {
		result.Items = nil
		return result, nil
	}

	result.Items = result.Items[in.Offset:]
	if limit < uint64(len(result.Items)) {
		result.Items = result.Items[:limit]
	}

	return result, nil
}

func getHostname(client *api_proto.ApiClient) string {
	if client.OsInfo == nil {
		return ""
	}
	return client.OsInfo.Hostname
}

// Should name completions for this query be handled by
// searchCompoundNames()?
func isCompoundCompletion(query string, custom_verbs []string) bool {
	head, tail := splitTrailingTerm(query)
	if head != "" {
		return true
	}

	operator, _ := splitIntoOperatorAndTerms(tail)
	return isAttributeOperator(operator, custom_verbs)
}

// Offer completions for the suggestion box: We complete the last
// term in the query and keep the rest of the query as is.
func (self *Indexer) searchCompoundNames(
	ctx context.Context,
	config_obj *config_proto.Config,
	in *api_proto.SearchClientsRequest,
	principal string) (*api_proto.SearchClientsResponse, error) {

	result := &api_proto.SearchClientsResponse{}
	head, tail := splitTrailingTerm(in.Query)

	var names []string
	operator, _ := splitIntoOperatorAndTerms(tail)
	if isAttributeOperator(operator, getCustomVerbs(config_obj)) {
		names = suggestAttributeTerms(tail)

	} else {
		// The trailing term is a single term so this is served by
		// the regular search.
		res, err := self.SearchClients(ctx, config_obj,
			&api_proto.SearchClientsRequest{
				Query:    tail,
				Limit:    in.Limit,
				NameOnly: true,
			}, principal)
		if err == nil {
			names = res.Names
		}
	}

	for _, name := range names {
		result.Names = append(result.Names, head+name)
	}

	return result, nil
}
