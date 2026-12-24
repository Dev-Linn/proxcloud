package admin

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
)

// The default plan prices MariaDB databases. Without its MariaDB rule nothing does: not the rule of the autoscale fee,
// which matches every engine, and not one for another engine or another version.
func TestDatabasePriced(t *testing.T) {
	raw, err := os.ReadFile("../../../deploy/seed/price-plan-seed.json")
	if err != nil {
		t.Fatal(err)
	}
	var seed struct {
		Rules []pricing.PricePlanRule `json:"rules"`
	}
	if err := json.Unmarshal(raw, &seed); err != nil || len(seed.Rules) == 0 {
		t.Fatalf("%d rules, %v", len(seed.Rules), err)
	}
	if !databasePriced(seed.Rules, "mariadb", "11.8") {
		t.Error("the default plan does not price MariaDB")
	}
	rest := slices.DeleteFunc(slices.Clone(seed.Rules), func(r pricing.PricePlanRule) bool { return strings.Contains(r.Name, "MariaDB") })
	if len(rest) != len(seed.Rules)-1 || databasePriced(rest, "mariadb", "11.8") {
		t.Error("without its rule MariaDB counts as priced")
	}
	free := pricing.PricePlanRule{TimeUnit: "month", ResourceType: "database_cluster", Prices: []pricing.PricePlanRulePrice{{AttributeName: "existence", Tiers: []pricing.PriceTier{}}}}
	if !databasePriced([]pricing.PricePlanRule{free}, "mariadb", "11.8") {
		t.Error("a rule that gives databases away knowingly does not count")
	}
	free.Filters = []pricing.PricePlanRuleFilter{{AttributeName: "version", Operator: "eq", Value: "11.4"}}
	if databasePriced([]pricing.PricePlanRule{free}, "mariadb", "11.8") {
		t.Error("a rule for 11.4 counts for 11.8")
	}
}
