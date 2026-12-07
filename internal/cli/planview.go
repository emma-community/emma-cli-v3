package cli

import (
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	emma "github.com/emma-community/emma-go-sdk-v3"
	"github.com/emma-community/emma-go-sdk-v3/gen/broker"

	"github.com/emma-community/emma-cli-v3/internal/output"
)

// planInfo is what a plan and a plan check have in common, for the table
// view: the projection with its price and limit verdict, the blockers and
// the product lines, including the ones the platform added.
type planInfo struct {
	id         uuid.UUID
	name       string
	version    int
	executable bool
	products   []broker.PlanProduct
	projection *broker.DeploymentPlanProjection
	money      *broker.MoneyLimitVerdict
	blockers   []broker.PlanBlocker
	open       []broker.OpenAttribute
	lastPrice  *broker.PlanLastPrice
}

func checkInfo(c *emma.PlanCheck) planInfo {
	return planInfo{
		name: c.Name, executable: c.IsExecutable, products: c.Products, projection: c.Projection,
		money: c.MoneyVerdict, blockers: c.Blockers, open: c.OpenAttributes,
	}
}

func planInfoOf(p *emma.Plan) planInfo {
	return planInfo{
		id: p.PlanId, name: p.Name, version: p.VersionNo, executable: p.IsExecutable,
		products: p.Products, projection: p.Projection, money: p.MoneyVerdict,
		blockers: deref(p.Blockers), open: deref(p.OpenAttributes), lastPrice: p.LastPrice,
	}
}

func deref[T any](p *[]T) []T {
	if p == nil {
		return nil
	}
	return *p
}

// price is the plan's monthly price, from the projection's cost delta, else
// the last price, else "unknown".
func (p planInfo) price() string {
	if p.projection != nil && p.projection.CostDelta != nil && p.projection.CostDelta.ProposedMonthlyAmount != nil {
		cd := p.projection.CostDelta
		s := fmt.Sprintf("%s %.2f/month (%s)", cd.Currency, *cd.ProposedMonthlyAmount, cd.Confidence)
		if cd.DeltaMonthlyAmount != nil && *cd.DeltaMonthlyAmount != *cd.ProposedMonthlyAmount {
			s += fmt.Sprintf(", change %+.2f", *cd.DeltaMonthlyAmount)
		}
		return s
	}
	if lp := p.lastPrice; lp != nil {
		return fmt.Sprintf("%s %.2f/month (%s, last priced %s)", lp.Currency, lp.MonthlyAmount, lp.Confidence, lp.PricedAt.UTC().Format(time.RFC3339))
	}
	return "unknown"
}

func (p planInfo) breaches() []broker.LimitHeadroom {
	if p.projection == nil || p.projection.LimitVerdict == nil {
		return nil
	}
	return deref(p.projection.LimitVerdict.Breaches)
}

func (p planInfo) limits() string {
	if p.projection == nil || p.projection.LimitVerdict == nil {
		return "unknown"
	}
	if p.projection.LimitVerdict.IsWithinLimits {
		return "within limits"
	}
	return fmt.Sprintf("%d breached", len(p.breaches()))
}

func (p planInfo) moneyLimits() string {
	if p.money == nil {
		return "unknown"
	}
	s := string(p.money.Status)
	if p.money.Reason != nil {
		s += ": " + *p.money.Reason
	}
	return s
}

// rows are the plan's table: one "Label:", value pair per row.
func (p planInfo) rows() [][]string {
	var rows [][]string
	add := func(k, v string) { rows = append(rows, []string{k, v}) }
	if p.id != uuid.Nil {
		add("Plan:", p.id.String())
	}
	add("Name:", p.name)
	if p.id != uuid.Nil {
		add("Version:", fmt.Sprint(p.version))
	}
	orderable := "yes"
	if !p.executable {
		orderable = fmt.Sprintf("no (%d blockers)", len(p.blockers))
	}
	add("Orderable:", orderable)
	add("Price:", p.price())
	add("Limits:", p.limits())
	add("Money limits:", p.moneyLimits())
	for _, l := range p.products {
		label := "Product:"
		if l.Origin != nil && *l.Origin != broker.PlanProductOriginREQUESTED && *l.Origin != broker.PlanProductOriginUSERADDED {
			label = "Prerequisite:"
			if *l.Origin != broker.PlanProductOriginPREREQUISITE {
				label = "Added:"
			}
		}
		add(label, lineText(l))
	}
	for _, b := range p.breaches() {
		add("Limit breach:", breachText(b))
	}
	for _, b := range p.blockers {
		add("Blocker:", blockerText(b))
	}
	if len(p.open) > 0 {
		add("Open attributes:", openText(p.open))
	}
	return rows
}

// maxOpenWidth is how wide the open attribute names of a table may run
// before the rest are counted; -o json lists every one, per line.
const maxOpenWidth = 60

// openText names the open attributes once each, the required ones first
// (marked so, and always named), then optional ones while they fit in
// maxOpenWidth, then how many more there are.
func openText(open []broker.OpenAttribute) string {
	var required, optional []string
	seen := map[string]bool{}
	for _, o := range open {
		if seen[o.AttributeKey] || o.IsDisabled != nil && *o.IsDisabled {
			continue
		}
		seen[o.AttributeKey] = true
		if o.IsMandatory != nil && *o.IsMandatory {
			required = append(required, o.AttributeKey+" (required)")
		} else {
			optional = append(optional, o.AttributeKey)
		}
	}
	shown := required
	width := len(strings.Join(shown, ", "))
	rest := 0
	for i, k := range optional {
		if width+len(k)+2 > maxOpenWidth && len(optional) > 1 {
			rest = len(optional) - i
			break
		}
		shown = append(shown, k)
		width += len(k) + 2
	}
	if rest == 0 {
		return strings.Join(shown, ", ")
	}
	return fmt.Sprintf("%s, +%d more (-o json lists them)", strings.Join(shown, ", "), rest)
}

func lineText(l broker.PlanProduct) string {
	s := l.ProductKey
	if l.OperationType != nil {
		s += " " + string(*l.OperationType)
	}
	if l.Quantity != nil && *l.Quantity != 1 {
		s += fmt.Sprintf(" ×%d", *l.Quantity)
	}
	if l.Origin != nil && *l.Origin != broker.PlanProductOriginREQUESTED && *l.Origin != broker.PlanProductOriginUSERADDED {
		s += " (" + strings.ToLower(strings.ReplaceAll(string(*l.Origin), "_", " ")) + ")"
	}
	return s
}

func breachText(b broker.LimitHeadroom) string {
	s := b.LimitKey
	if b.DemandAmount != nil {
		s += fmt.Sprintf(": demand %v", *b.DemandAmount)
	}
	if b.RemainingAmount != nil {
		s += fmt.Sprintf(", remaining %v", *b.RemainingAmount)
	}
	return s
}

func blockerText(b broker.PlanBlocker) string {
	s := string(b.BlockerKind)
	switch {
	case b.ProductKey != nil && b.AttributeKey != nil:
		s += " " + *b.ProductKey + "." + *b.AttributeKey
	case b.ProductKey != nil:
		s += " " + *b.ProductKey
	case b.AttributeKey != nil:
		s += " " + *b.AttributeKey
	}
	return s + ": " + b.Message
}

func planCheckView(c *emma.PlanCheck) output.View {
	return output.View{Data: c, Rows: checkInfo(c).rows(), Names: []string{c.Name}}
}

func planView(p *emma.Plan) output.View {
	return output.View{Data: p, Rows: planInfoOf(p).rows(), Names: []string{p.PlanId.String()}}
}

func planListView(pg *emma.PlanPage) output.View {
	rows := make([][]string, 0, len(pg.Content))
	names := make([]string, 0, len(pg.Content))
	for _, p := range pg.Content {
		price := "-"
		if lp := p.LastPrice; lp != nil {
			price = fmt.Sprintf("%s %.2f", lp.Currency, lp.MonthlyAmount)
		}
		rows = append(rows, []string{p.PlanId.String(), p.Name, fmt.Sprint(p.ProductCount), price, p.UpdatedAt.UTC().Format(time.RFC3339)})
		names = append(names, p.PlanId.String())
	}
	return output.View{
		Data:    output.NewList(pg.Content, pg.Number, pg.Size, int64(pg.TotalElements)),
		Headers: []string{"ID", "NAME", "PRODUCTS", "PRICE/MONTH", "UPDATED"}, Rows: rows, Names: names,
	}
}

// OrderResult is what plan order and apply print: the plan as it was
// ordered (when the CLI read it), the order the broker accepted, and, with
// --wait, the order's last status read.
type OrderResult struct {
	Plan     *emma.Plan          `json:"plan,omitempty"`
	Order    *emma.Order         `json:"order"`
	Progress *emma.OrderProgress `json:"progress,omitempty"`
}

func (r OrderResult) view() output.View {
	var rows [][]string
	add := func(k, v string) { rows = append(rows, []string{k, v}) }
	if r.Plan != nil {
		add("Plan:", r.Plan.PlanId.String()+" ("+r.Plan.Name+")")
	}
	add("Order:", r.Order.OrderId.String())
	if r.Progress != nil {
		add("Status:", r.Progress.Status)
		add("Stage:", string(r.Progress.Stage))
		if r.Progress.StatusReason != nil {
			add("Reason:", *r.Progress.StatusReason)
		}
	} else {
		add("Status:", string(r.Order.Status))
	}
	for _, pi := range deref(r.Order.ProductInstances) {
		add("Instance:", pi.ProductInstanceId.String()+" "+string(pi.Action))
	}
	return output.View{Data: r, Rows: rows, Names: []string{r.Order.OrderId.String()}}
}
