package admin

import (
	"context"

	"github.com/shopspring/decimal"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
)

// priceplan_repo.go holds the PricePlan / PricePlanRule store helpers the admin mutations need.
// PricePlan and PricePlanRule use a String `id` field stored as the String `_id` (a fresh
// 24-char hex string on a null id).
//
// The documents are kept as free-form pgdoc.M because PricePlanRule prices/filters/modifiers carry
// nested tier money and arbitrary attribute shapes that are passed through from the request body. The
// money round-tripping (a decimal string vs the request's JSON numbers) is a known fidelity gap,
// deferred.

// InsertPricePlanDoc saves a NEW plan: assign a freshly-generated hex
// String `_id` and insert. The doc is returned with `_id` set (callers shapeDoc it).
func (r *Repo) InsertPricePlanDoc(ctx context.Context, doc pgdoc.M) (pgdoc.M, error) {
	delete(doc, "id")
	delete(doc, "_id")
	doc["_id"] = pgdoc.NewID()
	if _, err := r.c(pricePlanCollection).InsertOne(ctx, doc); err != nil {
		return nil, err
	}
	return doc, nil
}

// PricePlanByID loads a plan by id: the raw plan doc, or (nil,nil) when absent.
func (r *Repo) PricePlanByID(ctx context.Context, id string) (pgdoc.M, error) {
	return r.FindDoc(ctx, pricePlanCollection, id)
}

// ReplacePricePlanDoc saves an EXISTING plan: id-preserving replace.
func (r *Repo) ReplacePricePlanDoc(ctx context.Context, id string, doc pgdoc.M) error {
	return r.ReplaceDoc(ctx, pricePlanCollection, id, doc)
}

// DeletePricePlanDoc deletes a plan → deleted count.
func (r *Repo) DeletePricePlanDoc(ctx context.Context, id string) (int64, error) {
	return r.DeleteDoc(ctx, pricePlanCollection, id)
}

// PricePlanUsedInExternalServices reports whether any externalService's
// `pricePlanIds` array contains this id (array containment).
func (r *Repo) PricePlanUsedInExternalServices(ctx context.Context, id string) (bool, error) {
	return r.c("externalService").Exists(ctx, pgdoc.M{"pricePlanIds": pgdoc.M{"$contains": id}})
}

// PricePlanUsedInProjects reports whether any project's services
// array has an element referencing this price plan (`services[].pricePlanId`).
func (r *Repo) PricePlanUsedInProjects(ctx context.Context, id string) (bool, error) {
	return r.c("project").Exists(ctx, pgdoc.M{"services": pgdoc.M{"$contains": pgdoc.M{"pricePlanId": id}}})
}

// ── PricePlanRule ─────────────────────────────────────────────────────────────────────────────────

// InsertPricePlanRuleDoc saves a NEW rule (fresh hex String `_id`).
func (r *Repo) InsertPricePlanRuleDoc(ctx context.Context, doc pgdoc.M) (pgdoc.M, error) {
	delete(doc, "id")
	delete(doc, "_id")
	doc["_id"] = pgdoc.NewID()
	if _, err := r.c(pricePlanRuleCollection).InsertOne(ctx, doc); err != nil {
		return nil, err
	}
	return doc, nil
}

// PricePlanRuleByID loads a rule by id: the raw rule doc, or (nil,nil).
func (r *Repo) PricePlanRuleByID(ctx context.Context, id string) (pgdoc.M, error) {
	return r.FindDoc(ctx, pricePlanRuleCollection, id)
}

// ReplacePricePlanRuleDoc saves an EXISTING rule (id-preserving).
func (r *Repo) ReplacePricePlanRuleDoc(ctx context.Context, id string, doc pgdoc.M) error {
	return r.ReplaceDoc(ctx, pricePlanRuleCollection, id, doc)
}

// DeletePricePlanRuleDoc deletes a rule → deleted count.
func (r *Repo) DeletePricePlanRuleDoc(ctx context.Context, id string) (int64, error) {
	return r.DeleteDoc(ctx, pricePlanRuleCollection, id)
}

// PricePlanRuleUsage counts the OPEN bills on which the rule's applied amounts add up to a non-zero sum, and sums
// what the rule applied on them: Σ appliedPricePlanRules[rule].appliedAmounts.netAmount over their items, in the
// base currency every item accrues in, before the item's cap, adjustments and tax. A rule that rates to 0 is recorded
// on an item only when another rule charges it, so a bill where it holds 0 is not counted.
// ponytail: no index on bill; each read scans every bill row (one per profile and month), add one if that grows.
func (r *Repo) PricePlanRuleUsage(ctx context.Context, ruleID string) (int, decimal.Decimal, error) {
	var bills []struct {
		Items []struct {
			AppliedPricePlanRules []struct {
				PricePlanRuleID string `json:"pricePlanRuleId"`
				AppliedAmounts  []struct {
					NetAmount decimal.Decimal `json:"netAmount"`
				} `json:"appliedAmounts"`
			} `json:"appliedPricePlanRules"`
		} `json:"items"`
	}
	if err := r.c("bill").Find(ctx, pgdoc.M{
		"status": "OPEN",
		"items":  pgdoc.M{"$elemMatch": pgdoc.M{"appliedPricePlanRules": []pgdoc.M{{"pricePlanRuleId": ruleID}}}},
	}, &bills); err != nil {
		return 0, decimal.Zero, err
	}
	count, total := 0, decimal.Zero
	for _, b := range bills {
		sum := decimal.Zero
		for _, it := range b.Items {
			for _, ap := range it.AppliedPricePlanRules {
				if ap.PricePlanRuleID != ruleID {
					continue
				}
				for _, a := range ap.AppliedAmounts {
					sum = sum.Add(a.NetAmount)
				}
			}
		}
		if !sum.IsZero() {
			count++
		}
		total = total.Add(sum)
	}
	return count, total, nil
}

// PricePlanRulesByPlanID loads all rules for a plan: the raw rule docs
// (never nil).
func (r *Repo) PricePlanRulesByPlanID(ctx context.Context, pricePlanID string) ([]pgdoc.M, error) {
	out := []pgdoc.M{}
	if err := r.c(pricePlanRuleCollection).Find(ctx, pgdoc.M{"pricePlanId": pricePlanID}, &out, pgdoc.Sort(pgdoc.Asc("_id"))); err != nil {
		return nil, err
	}
	return out, nil
}

// DeletePricePlanRulesByPlanID deletes every rule of a price plan (the delete cascade that
// removes all rules belonging to the plan).
func (r *Repo) DeletePricePlanRulesByPlanID(ctx context.Context, pricePlanID string) error {
	_, err := r.c(pricePlanRuleCollection).DeleteMany(ctx, pgdoc.M{"pricePlanId": pricePlanID})
	return err
}

// PricePlanRuleByPlanIDAndName loads a rule by (plan,name): the matching
// rule, or (nil,nil) when none (used by the clone same-name conflict check).
func (r *Repo) PricePlanRuleByPlanIDAndName(ctx context.Context, pricePlanID, name string) (pgdoc.M, error) {
	var doc pgdoc.M
	found, err := r.c(pricePlanRuleCollection).FindOne(ctx,
		pgdoc.M{"pricePlanId": pricePlanID, "name": name}, &doc)
	if err != nil || !found {
		return nil, err
	}
	return doc, nil
}

// SetPricePlanRuleField persists a single default attribute field on a rule.
func (r *Repo) SetPricePlanRuleField(ctx context.Context, id, field string, value any) (int64, error) {
	ok, err := r.c(pricePlanRuleCollection).SetByID(ctx, id, pgdoc.M{field: value}, nil)
	if err != nil {
		return 0, err
	}
	if ok {
		return 1, nil
	}
	return 0, nil
}
