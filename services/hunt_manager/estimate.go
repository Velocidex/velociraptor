package hunt_manager

import (
	"context"
	"errors"
	"fmt"
	"time"

	actions_proto "www.velocidex.com/golang/velociraptor/actions/proto"
	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
	"www.velocidex.com/golang/velociraptor/services"
)

// ErrInvalidCondition is a hunt condition that can't be matched, such
// as a bad regex.
var ErrInvalidCondition = errors.New("invalid hunt condition")

// EstimateHuntClients counts the clients a hunt with this condition
// would schedule on now. With last_active (seconds) set, only clients
// seen that recently count. The GUI's estimate (EstimateHunt) and the
// hunt_estimate() VQL function both use it.
func EstimateHuntClients(
	ctx context.Context,
	org_config_obj *config_proto.Config,
	condition *api_proto.HuntCondition,
	last_active uint64) (uint64, error) {

	client_info_manager, err := services.GetClientInfoManager(org_config_obj)
	if err != nil {
		return 0, err
	}

	indexer, err := services.GetIndexer(org_config_obj)
	if err != nil {
		return 0, err
	}

	now := uint64(time.Now().UnixNano() / 1000)

	is_client_recent := func(client_id string, seen map[string]bool) {
		// We don't care about last active status
		if last_active == 0 {
			seen[client_id] = true
			return
		}

		stats, err := client_info_manager.GetStats(ctx, client_id)
		if err == nil && now-last_active*1000000 < stats.Ping {
			seen[client_id] = true
		}
	}

	matcher, err := ValidateHuntCondition(org_config_obj, condition)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", ErrInvalidCondition, err)
	}

	matches_client_info := func(client_id string) bool {
		if !matcher.NeedsClientInfo() {
			return true
		}

		matched, err := services.GetClientInfoItem(ctx, org_config_obj, client_id,
			func(record *actions_proto.ClientInfo) (interface{}, error) {
				return matcher.MatchClientInfo(record), nil
			})
		return err == nil && matched.(bool)
	}

	// Start from the clients that have any one of the included
	// labels, or from all the clients when there are none.
	terms := []string{"all"}
	labels := condition.GetLabels().GetLabel()
	if len(labels) > 0 {
		terms = nil
		for _, label := range labels {
			terms = append(terms, "label:"+label)
		}
	}

	seen := make(map[string]bool)
	for _, term := range terms {
		for hit := range indexer.SearchIndexWithPrefix(
			ctx, org_config_obj, term) {
			if !seen[hit.Entity] && matches_client_info(hit.Entity) {
				is_client_recent(hit.Entity, seen)
			}
		}
	}

	// Remove any excluded labels.
	for _, label := range condition.GetExcludedLabels().GetLabel() {
		for entity := range indexer.SearchIndexWithPrefix(
			ctx, org_config_obj, "label:"+label) {
			delete(seen, entity.Entity)
		}
	}

	// The searches end early when the time runs out.
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	return uint64(len(seen)), nil
}
