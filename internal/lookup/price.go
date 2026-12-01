package lookup

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"sync"

	"github.com/google/uuid"

	emma "github.com/emma-community/emma-go-sdk-v3"
	"github.com/emma-community/emma-go-sdk-v3/gen/broker"
)

// Attribute keys a priced variant is read by.
const (
	AttrCPUType     = "cpuType"
	AttrCPUCount    = "cpuCount"
	AttrRAM         = "ramSizeMb"
	AttrComputeType = "providerComputeType"
	AttrDataCenter  = "dataCenterName"
)

// Variant is one place the product can be ordered at, priced: the
// cheapest configuration the platform found there for the lines.
type Variant struct {
	ProviderCode string `json:"providerCode"`
	// LocationCode is the platform's place (hetzner-hel1); DataCenterName
	// the product line's data centre there (hel1), as a plan file and
	// --location take it.
	LocationCode        string  `json:"locationCode"`
	DataCenterName      string  `json:"dataCenterName,omitempty"`
	ProviderComputeType string  `json:"providerComputeType,omitempty"`
	CPUType             string  `json:"cpuType,omitempty"`
	CPUCount            string  `json:"cpuCount,omitempty"`
	RAMSizeMb           string  `json:"ramSizeMb,omitempty"`
	MonthlyAmount       float64 `json:"monthlyAmount"`
	Currency            string  `json:"currency"`
	// ChosenConfiguration is every value the platform chose, per line.
	ChosenConfiguration []broker.KeyedAttributeValue `json:"chosenConfiguration"`
}

// Quote is the price request of a product line and the members created
// with it, and how to read its answer.
type Quote struct {
	// Lines are the request's product lines; Root is the product's.
	Lines []emma.PriceLine
	Root  uuid.UUID
	// ProviderCodes and LocationCodes bound the places priced (empty: all).
	ProviderCodes, LocationCodes []string
	// CPUTypes, when the product line leaves cpuType to the caller, are
	// the values to price it at, one request each; their variants are
	// merged. Empty: the lines as they are.
	CPUTypes []string
}

// Cheapest prices q (POST {project}/prices, one request per CPU type, in
// parallel) and returns the variants cheapest first, one per place: where
// several CPU types are sold at a place, the cheapest. Ties keep the
// platform's order, the earlier CPU type first. Saves nothing. Needs
// MANAGE.
//
// TODO(SDK broker pin v0.2.1): candidates.perPlace (1–10) lists the other
// machines sold at each place; SDK v0.1.0 (broker v0.2.0) cannot send it,
// so each place shows its cheapest machine only.
//
// SDK: should become a Client.Cheapest over Client.Price, with perPlace.
func Cheapest(ctx context.Context, c *emma.Client, q Quote) ([]Variant, error) {
	types := q.CPUTypes
	if len(types) == 0 {
		types = []string{""}
	}
	results := make([][]Variant, len(types))
	errs := make([]error, len(types))
	var wg sync.WaitGroup
	for i, t := range types {
		wg.Go(func() {
			p, err := c.Price(ctx, q.request(t))
			if err != nil {
				errs[i] = err
				return
			}
			results[i] = Variants(p, q.Root, t)
		})
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return Merge(results...), nil
}

// request is q's price request with the product line's cpuType set to t
// ("" leaves the lines as they are).
func (q Quote) request(t string) emma.PriceRequest {
	lines := slices.Clone(q.Lines)
	for i, l := range lines {
		if l.EphemeralId != q.Root || t == "" {
			continue
		}
		var attrs []broker.ProductAttributeValue
		if l.Attributes != nil {
			for _, a := range *l.Attributes {
				if a.AttributeKey != AttrCPUType {
					attrs = append(attrs, a)
				}
			}
		}
		attrs = append(attrs, broker.ProductAttributeValue{AttributeKey: AttrCPUType, Value: t})
		lines[i].Attributes = &attrs
	}
	req := emma.PriceRequest{Products: lines}
	candidates := map[string][]string{}
	if len(q.ProviderCodes) > 0 {
		candidates["providerCodes"] = q.ProviderCodes
	}
	if len(q.LocationCodes) > 0 {
		candidates["locationCodes"] = q.LocationCodes
	}
	if len(candidates) > 0 {
		// The generated candidates type is anonymous: decode into it.
		b, _ := json.Marshal(candidates)
		_ = json.Unmarshal(b, &req.Candidates)
	}
	return req
}

// Variants reads p's variants, the root line's values out of each
// variant's chosen configuration; cpuType is the CPU type the request
// asked for, which the answer does not repeat.
func Variants(p *emma.Price, root uuid.UUID, cpuType string) []Variant {
	out := make([]Variant, 0, len(p.Variants))
	for _, v := range p.Variants {
		row := Variant{ProviderCode: v.ProviderCode, LocationCode: v.LocationCode, CPUType: cpuType, Currency: p.Currency,
			ChosenConfiguration: v.ChosenConfiguration}
		if v.TotalMonthlyAmount != nil {
			row.MonthlyAmount = *v.TotalMonthlyAmount
		}
		for _, ch := range v.ChosenConfiguration {
			if ch.EphemeralId != root {
				continue
			}
			s := text(ch.Value)
			switch ch.AttributeKey {
			case AttrDataCenter:
				row.DataCenterName = s
			case AttrComputeType:
				row.ProviderComputeType = s
			case AttrCPUType:
				row.CPUType = s
			case AttrCPUCount:
				row.CPUCount = s
			case AttrRAM:
				row.RAMSizeMb = s
			}
		}
		out = append(out, row)
	}
	return out
}

// text formats a value the platform answered: numbers without an exponent.
func text(v any) string {
	if f, ok := v.(float64); ok {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	return fmt.Sprint(v)
}

// Merge joins variant lists, each cheapest first, into one cheapest first
// with one variant per place (provider and location): the cheapest, the
// earlier list winning a tie. Equal prices keep their order.
func Merge(lists ...[]Variant) []Variant {
	var all []Variant
	for _, l := range lists {
		all = append(all, l...)
	}
	slices.SortStableFunc(all, func(a, b Variant) int { return cmp.Compare(a.MonthlyAmount, b.MonthlyAmount) })
	seen := map[[2]string]bool{}
	out := make([]Variant, 0, len(all))
	for _, v := range all {
		k := [2]string{v.ProviderCode, v.LocationCode}
		if !seen[k] {
			seen[k] = true
			out = append(out, v)
		}
	}
	return out
}
