package cli

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	emma "github.com/emma-community/emma-go-sdk-v3"
	"github.com/emma-community/emma-go-sdk-v3/gen/broker"

	"github.com/emma-community/emma-cli-v3/internal/exitcode"
	"github.com/emma-community/emma-cli-v3/internal/lookup"
	"github.com/emma-community/emma-cli-v3/internal/output"
	"github.com/emma-community/emma-cli-v3/internal/planfile"
)

func (a *App) providerCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "provider",
		Short: "Look up the providers your project orders through",
		Long:  "Look up the providers your project orders through and its provider accounts there.",
	}
	cmd.AddCommand(a.providerAccountsCmd())
	return cmd
}

func (a *App) providerAccountsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "accounts",
		Short: "List the provider account each orderable provider uses",
		Long: `List, for every provider your project orders through and each of its
connectors, the provider account an order there uses: the providerAccountId
a plan file's lines carry.

The platform derives the account where the project group has one connected
account for the connector; where it has several, the ACCOUNT column lists
them and a plan line must name one. Saves nothing. Needs MANAGE: the lookup
is a configuration resolution, which an app below MANAGE is refused (exit 6).

-o name prints the account ids, one per line; -o json lists
{providerCode, connectorName, accountRequired, providerAccountId,
providerAccountIds}.`,
		Example: `  emma provider accounts
  emma product template virtual-machine --provider HETZNER --location hel1 \
    --set "products[*].attributes.providerAccountId=$(emma provider accounts -o json |
      jq -r '.items[] | select(.connectorName=="hetzner") | .providerAccountId')"`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, _, err := a.client(cmd.Context())
			if err != nil {
				return err
			}
			accounts, err := lookup.ProviderAccounts(cmd.Context(), c)
			if err != nil {
				return err
			}
			rows := make([][]string, 0, len(accounts))
			var names []string
			for _, ac := range accounts {
				rows = append(rows, []string{ac.ProviderCode, ac.ConnectorName, accountCell(ac)})
				names = append(names, ac.ProviderAccountIDs...)
			}
			return a.render(output.View{
				Data:    output.NewList(accounts, 0, len(accounts), int64(len(accounts))),
				Headers: []string{"PROVIDER", "CONNECTOR", "ACCOUNT"}, Rows: rows, Names: names,
			})
		},
	}
}

// accountCell says which account a connector orders with.
func accountCell(ac lookup.ProviderAccount) string {
	switch {
	case !ac.AccountRequired:
		return "(none needed)"
	case ac.ProviderAccountID != "":
		return ac.ProviderAccountID
	case len(ac.ProviderAccountIDs) == 0:
		return "(no account connected)"
	}
	return "one of " + strings.Join(ac.ProviderAccountIDs, ", ")
}

// fillAccount gives the template's product line the provider account the
// platform left a placeholder without naming what it may be, from the
// account lookup of its connector: the account when there is one, the
// candidates in the placeholder when there are several.
func (a *App) fillAccount(cmd *cobra.Command, c *emma.Client, file *planfile.File) error {
	conn, ok := file.Value(lookup.AttrConnector)
	if !ok || !file.Unanswered(lookup.AttrProviderAccount) {
		return nil
	}
	accounts, err := lookup.ProviderAccounts(cmd.Context(), c)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(accounts, func(ac lookup.ProviderAccount) bool { return ac.ConnectorName == fmt.Sprint(conn) })
	switch {
	case i < 0:
	case accounts[i].ProviderAccountID != "":
		file.Fill(lookup.AttrProviderAccount, accounts[i].ProviderAccountID, "emma provider accounts")
	case len(accounts[i].ProviderAccountIDs) > 0:
		file.Offer(lookup.AttrProviderAccount, accounts[i].ProviderAccountIDs)
	}
	return nil
}

// shapePageSize bounds the rows fillShape reads of one compute type: one
// is usual, and more than a page of them cannot be told to agree.
const shapePageSize = 20

// fillShape gives the template's product line the values its compute type
// fixes (cpuType, cpuCount, ramSizeMb) that --set did not give, read from
// the type's rows at loc as `emma product types` lists them. Without it a
// SHARED-only type such as Hetzner's cx23 keeps the product's default
// cpuType, STANDARD, and the plan cannot be priced. A value the rows do not
// agree on stays as it was. It does nothing unless the plan is placed and
// the line names its compute type.
func (a *App) fillShape(cmd *cobra.Command, c *emma.Client, file *planfile.File, d *emma.ProductDetail, loc *emma.Location) error {
	ct, ok := file.Value(lookup.AttrComputeType)
	if !ok || loc == nil {
		return nil
	}
	var keys []string // the catalogue refuses a column that is also selected
	for _, k := range typeAttributes {
		if k != lookup.AttrComputeType && planfile.HasAttribute(d, k) {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	line := file.RootID()
	sel := []broker.KeyedAttributeValue{
		{AttributeKey: "providerCode", EphemeralId: line, Value: loc.ProviderCode},
		{AttributeKey: lookup.AttrDataCenter, EphemeralId: line, Value: loc.Code},
		{AttributeKey: lookup.AttrComputeType, EphemeralId: line, Value: ct},
	}
	pg, rows, err := a.combinations(cmd, c, d.ProductKey, keys, line, sel, emma.PageRequest{Size: shapePageSize})
	if err != nil {
		return err
	}
	if pg.TotalElements > len(rows) {
		return nil
	}
	if len(rows) == 0 {
		return exitcode.Usagef("%s %v is not sold at %s/%s: emma product types %s --provider %s --location %s lists the ones that are",
			lookup.AttrComputeType, ct, loc.ProviderCode, loc.Code, d.ProductKey, loc.ProviderCode, loc.Code)
	}
	for i, k := range keys {
		agree := !file.Given(k) && rows[0][i] != ""
		for _, r := range rows[1:] {
			agree = agree && r[i] == rows[0][i]
		}
		for _, v := range pg.Content[0].Values {
			if agree && v.AttributeKey == k {
				file.SetRoot(k, v.Value, "emma product types")
			}
		}
	}
	return nil
}

// Key attributes of a machine: customerKey is the CKM id of one of the
// company's SSH keys; sshKeyId is the same key's /v1/ssh-keys id, which an
// order may name it by instead.
const (
	attrCustomerKey = "customerKey"
	attrSSHKeyID    = "sshKeyId"
)

// requireKey makes the template's SSH key a value the plan still needs
// when the product takes one and --set gave neither customerKey nor
// sshKeyId. The platform's configuration answer calls customerKey optional,
// but the catalogue refuses a machine without one
// (MISSING_PRODUCT_ATTRIBUTE, dev 2026-12-07), so the template asks for it
// rather than leave it to plan check.
func requireKey(file *planfile.File, d *emma.ProductDetail) {
	if !planfile.HasAttribute(d, attrCustomerKey) || file.Given(attrCustomerKey) || file.Given(attrSSHKeyID) {
		return
	}
	file.Require(attrCustomerKey, "string, the customerKey of one of the company's SSH keys (or drop it and set sshKeyId)")
}

// A subnetwork's address range: the platform calls it optional, with no
// default.
const (
	keySubnetwork    = "subnetwork"
	attrAddressSpace = "addressSpace"
)

// requireAddressSpace makes the addressSpace of every subnetwork line the
// template creates a value the plan still needs. The platform's answers
// leave it out and plan check accepts the plan, but Hetzner's connector
// refuses a subnetwork without one ("invalid subnetwork", dev 2026-12-07),
// after the order is placed. A subnetwork the plan links to instead
// (--use, or one the platform found) is not a line and is left alone.
func requireAddressSpace(file *planfile.File) {
	file.RequireOn(keySubnetwork, attrAddressSpace, "string, a CIDR range that holds the subnet's cidr, for example 10.20.0.0/16")
}

// typeAttributes are what `product types` lists of a compute type: the
// type and the shape it implies, where the product has them.
var typeAttributes = []string{lookup.AttrComputeType, lookup.AttrCPUType, lookup.AttrCPUCount, lookup.AttrRAM}

type typesFlags struct {
	provider, location string
	pageFlags
}

func (a *App) productTypesCmd() *cobra.Command {
	var f typesFlags
	cmd := &cobra.Command{
		Use:   "types KEY --provider P --location L",
		Short: "List the compute types sold at a location, cheapest first",
		Long: `List the compute types (providerComputeType) of a product sold at one
location of a provider in your project, with the CPU type, CPU count and
RAM each implies, cheapest first as the platform ranks them (no price is
shown: emma product cheapest prices them). Saves nothing; needs MANAGE.

--location is a location code (hel1, eu-west-3) or its id, as for
` + "`emma product template`" + `. The same list is

  emma product shapes KEY -a providerComputeType -a cpuType -a cpuCount -a ramSizeMb \
    --where providerCode=P --where dataCenterName=L

-o name prints the compute types.`,
		Example: `  emma product types virtual-machine --provider HETZNER --location hel1
  emma product types virtual-machine --provider HETZNER --location hel1 -o name | head -1`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error { return a.types(cmd, args[0], f) },
	}
	cmd.Flags().StringVar(&f.provider, "provider", "", "provider code, for example HETZNER (required)")
	cmd.Flags().StringVar(&f.location, "location", "", "location code or id at --provider, for example hel1 (required)")
	_ = cmd.MarkFlagRequired("provider")
	_ = cmd.MarkFlagRequired("location")
	f.bind(cmd)
	return cmd
}

func (a *App) types(cmd *cobra.Command, key string, f typesFlags) error {
	pr, err := f.request()
	if err != nil {
		return err
	}
	ctx := cmd.Context()
	c, _, err := a.client(ctx)
	if err != nil {
		return err
	}
	d, err := c.Products().Get(ctx, key)
	if err != nil {
		return err
	}
	if !planfile.HasAttribute(d, lookup.AttrComputeType) {
		return exitcode.Usagef("product %q has no %s: list its shapes with `emma product shapes %s`", key, lookup.AttrComputeType, key)
	}
	var attrs []string
	for _, k := range typeAttributes {
		if planfile.HasAttribute(d, k) {
			attrs = append(attrs, k)
		}
	}
	locs, err := c.Products().Locations(ctx)
	if err != nil {
		return err
	}
	loc, err := pickLocation(locs, f.provider, f.location)
	if err != nil {
		return err
	}
	line := a.newID()
	selections := []broker.KeyedAttributeValue{
		{AttributeKey: "providerCode", EphemeralId: line, Value: loc.ProviderCode},
		{AttributeKey: lookup.AttrDataCenter, EphemeralId: line, Value: loc.Code},
	}
	pg, rows, err := a.combinations(cmd, c, key, attrs, line, selections, pr)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(rows))
	for _, r := range rows {
		names = append(names, r[0])
	}
	return a.render(output.View{
		Data:    output.NewList(pg.Content, pg.Number, pg.Size, int64(pg.TotalElements)),
		Headers: []string{"TYPE", "CPU TYPE", "CPU", "RAM MB"}[:len(attrs)], Rows: rows, Names: names,
	})
}

type cheapestFlags struct {
	provider, location, cpuType string
	cpu, ram, limit, perPlace   int
}

func (a *App) productCheapestCmd() *cobra.Command {
	var f cheapestFlags
	cmd := &cobra.Command{
		Use:   "cheapest KEY",
		Short: "List the cheapest places and shapes to order a product at",
		Long: `Price a product, with the members the platform creates with it (a
virtual machine's system volume), at every place your project orders at,
and list the places cheapest first: provider, data centre, the compute type
the platform chose there, its CPU and RAM, and the monthly price of the
product and its members. Prerequisites (a machine's network chain) are not
priced. Saves nothing; needs MANAGE.

--cpu and --ram are lower bounds (default 1 CPU, 1024 MB): a place offers
its cheapest machine with at least that much. --cpu-type picks the CPU type
(SHARED, STANDARD, HPC); without it every CPU type the product takes is
priced and each place shows its cheapest. --provider and --location keep the
places of that provider or location code. --limit caps the rows (default
10; 0 for all).

Each place shows its cheapest machine. --per-place N (1–10) lists up to N
machines per place: its cheapest, then the other machines sold there
(another compute type), each its own row with the place repeated, every
row ranked together by price, so a place's machines need not be adjacent.
A place may list fewer than N.

Order the one you pick with the place and type it names:

  emma product template KEY --provider PROVIDER --location DATACENTRE \
    --set 'products[KEY].attributes.providerComputeType=TYPE' > plan.yaml

-o name prints PROVIDER DATACENTRE TYPE per row; -o json the rows with
every value the platform chose (chosenConfiguration).`,
		Example: `  emma product cheapest virtual-machine
  emma product cheapest virtual-machine --cpu 4 --ram 8192 --provider HETZNER
  emma product cheapest virtual-machine --provider HETZNER --location hel1 --per-place 5
  read -r p l t <<< "$(emma product cheapest virtual-machine --limit 1 -o name)"`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error { return a.cheapest(cmd, args[0], f) },
	}
	fl := cmd.Flags()
	fl.StringVar(&f.provider, "provider", "", "keep the places of this provider code, for example HETZNER")
	fl.StringVar(&f.location, "location", "", "keep the places of this location code, for example hel1")
	fl.StringVar(&f.cpuType, "cpu-type", "", "CPU type: SHARED, STANDARD or HPC (default: each, cheapest per place)")
	fl.IntVar(&f.cpu, "cpu", 1, "at least this many CPUs")
	fl.IntVar(&f.ram, "ram", 1024, "at least this much RAM, in MB")
	fl.IntVar(&f.limit, "limit", 10, "rows to show; 0 for all")
	fl.IntVar(&f.perPlace, "per-place", 1, "machines to list per place, cheapest first (1–10)")
	return cmd
}

func (a *App) cheapest(cmd *cobra.Command, key string, f cheapestFlags) error {
	if f.cpu < 1 || f.ram < 1 || f.limit < 0 {
		return exitcode.Usagef("--cpu and --ram must be ≥ 1 and --limit ≥ 0")
	}
	if f.perPlace < 1 || f.perPlace > lookup.MaxPerPlace {
		return exitcode.Usagef("--per-place must be 1–%d", lookup.MaxPerPlace)
	}
	ctx := cmd.Context()
	c, _, err := a.client(ctx)
	if err != nil {
		return err
	}
	d, err := c.Products().Get(ctx, key)
	if err != nil {
		return err
	}
	file := planfile.Template(planfile.TemplateInput{Product: d, Name: key + "-" + a.suffix(), ID: a.newID()})
	q := lookup.Quote{Root: file.RootID(), PerPlace: f.perPlace}
	for _, s := range []struct {
		flag, key string
		value     int
	}{{"cpu", lookup.AttrCPUCount, f.cpu}, {"ram", lookup.AttrRAM, f.ram}} {
		switch {
		case planfile.HasAttribute(d, s.key):
			if _, err := file.Set("products[0].attributes."+s.key+"="+strconv.Itoa(s.value), true); err != nil {
				return err
			}
		case cmd.Flags().Changed(s.flag):
			return exitcode.Usagef("--%s: product %q has no %s", s.flag, key, s.key)
		}
	}
	if planfile.HasAttribute(d, lookup.AttrCPUType) {
		q.CPUTypes = planfile.PermittedValues(d, lookup.AttrCPUType)
		if f.cpuType != "" {
			t := strings.ToUpper(f.cpuType)
			if len(q.CPUTypes) > 0 && !slices.Contains(q.CPUTypes, t) {
				return exitcode.Usagef("--cpu-type %q: want one of %s", f.cpuType, strings.Join(q.CPUTypes, ", "))
			}
			q.CPUTypes = []string{t}
		}
	} else if f.cpuType != "" {
		return exitcode.Usagef("--cpu-type: product %q has no %s", key, lookup.AttrCPUType)
	}
	if err := a.members(cmd, c, file); err != nil {
		return err
	}
	q.Lines = file.PriceLines()
	if f.provider != "" {
		q.ProviderCodes = []string{strings.ToUpper(f.provider)}
	}
	if f.location != "" {
		q.LocationCodes = []string{f.location}
	}
	variants, err := lookup.Cheapest(ctx, c, q)
	if err != nil {
		return err
	}
	total := len(variants)
	if f.limit > 0 && len(variants) > f.limit {
		variants = variants[:f.limit]
	}
	rows := make([][]string, 0, len(variants))
	names := make([]string, 0, len(variants))
	for _, v := range variants {
		rows = append(rows, []string{v.ProviderCode, v.DataCenterName, v.ProviderComputeType, v.CPUType, v.CPUCount, v.RAMSizeMb,
			fmt.Sprintf("%.2f %s", v.MonthlyAmount, v.Currency)})
		names = append(names, strings.Join([]string{v.ProviderCode, v.DataCenterName, v.ProviderComputeType}, " "))
	}
	var title []string
	switch {
	case total <= len(variants):
	case f.perPlace > 1:
		title = []string{fmt.Sprintf("The %d cheapest of %d machines (--limit 0 for all):", len(variants), total)}
	default:
		title = []string{fmt.Sprintf("The %d cheapest of %d places (--limit 0 for all):", len(variants), total)}
	}
	return a.render(output.View{
		Data:    output.NewList(variants, 0, len(variants), int64(total)),
		Title:   title,
		Headers: []string{"PROVIDER", "LOCATION", "TYPE", "CPU TYPE", "CPU", "RAM MB", "MONTHLY"}, Rows: rows, Names: names,
	})
}

// members adds to file the members the platform creates with its product
// (a machine's system volume), from the configuration resolution the
// template uses, without the prerequisites.
func (a *App) members(cmd *cobra.Command, c *emma.Client, file *planfile.File) error {
	ctx := cmd.Context()
	cfg, err := c.ResolveConfiguration(ctx, file.ConfigurationRequest())
	if err != nil {
		return err
	}
	t := planfile.Topology{Configuration: cfg, Products: map[string]*emma.ProductDetail{}}
	for _, key := range planfile.ProductKeys(cfg, nil) {
		if key == file.Products[0].ProductKey {
			continue
		}
		if t.Products[key], err = c.Products().Get(ctx, key); err != nil {
			return err
		}
	}
	return file.AddTopology(t)
}
