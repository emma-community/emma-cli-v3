package cli

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	emma "github.com/emma-community/emma-go-sdk-v3"
	"github.com/emma-community/emma-go-sdk-v3/gen/broker"

	"github.com/emma-community/emma-cli-v3/internal/exitcode"
	"github.com/emma-community/emma-cli-v3/internal/lookup"
	"github.com/emma-community/emma-cli-v3/internal/output"
	"github.com/emma-community/emma-cli-v3/internal/planfile"
)

func (a *App) productCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "product",
		Short: "Browse the product catalogue and start plan files",
		Long: `Browse the products the platform offers, the valid combinations of their
attributes (shapes) and their attributes' JSON Schema, and print a starter
plan file for one of them.

A product is what can be ordered (network, virtual-machine, data-volume…);
what an order creates is a product instance.`,
	}
	cmd.AddCommand(a.productListCmd(), a.productGetCmd(), a.productTemplateCmd(), a.productShapesCmd(), a.productSchemaCmd(),
		a.productTypesCmd(), a.productCheapestCmd())
	return cmd
}

// pageFlags are the --page and --size of a list command.
type pageFlags struct{ page, size int }

func (p *pageFlags) bind(cmd *cobra.Command) {
	cmd.Flags().IntVar(&p.page, "page", 0, "page to show, from 0")
	cmd.Flags().IntVar(&p.size, "size", 20, "items per page")
}

func (p pageFlags) request() (emma.PageRequest, error) {
	if p.page < 0 || p.size < 1 {
		return emma.PageRequest{}, exitcode.Usagef("--page must be ≥ 0 and --size ≥ 1")
	}
	return emma.PageRequest{Page: p.page, Size: p.size}, nil
}

func (a *App) productListCmd() *cobra.Command {
	var pf pageFlags
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the products the platform offers",
		Long:  "List the products the platform offers. -o name prints the product keys.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			pr, err := pf.request()
			if err != nil {
				return err
			}
			c, _, err := a.client(cmd.Context())
			if err != nil {
				return err
			}
			pg, err := c.Products().List(cmd.Context(), pr)
			if err != nil {
				return err
			}
			rows := make([][]string, 0, len(pg.Content))
			names := make([]string, 0, len(pg.Content))
			for _, p := range pg.Content {
				rows = append(rows, []string{p.ProductKey, p.Name, scopes(p.ScopeLevels)})
				names = append(names, p.ProductKey)
			}
			err = a.render(output.View{
				Data:    output.NewList(pg.Content, pg.Number, pg.Size, int64(pg.TotalElements)),
				Headers: []string{"KEY", "NAME", "SCOPES"}, Rows: rows, Names: names,
			})
			a.listHint(len(pg.Content), pg.Number, pg.Size, int64(pg.TotalElements))
			return err
		},
	}
	pf.bind(cmd)
	return cmd
}

func scopes(levels []broker.ProductScopeLevel) string {
	s := make([]string, len(levels))
	for i, l := range levels {
		s[i] = string(l)
	}
	return strings.Join(s, ",")
}

func (a *App) productGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "get KEY",
		Short: "Show a product and its attributes",
		Long:  "Show a product and the definition of each of its attributes. -o json prints the SDK's ProductDetail.",
		Example: `  emma product get network
  emma product get virtual-machine -o json`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			d, err := a.product(cmd, args[0])
			if err != nil {
				return err
			}
			desc := ""
			if d.Description != nil {
				desc = *d.Description
			}
			return a.render(output.View{
				Data: d,
				Title: []string{
					fmt.Sprintf("Product:  %s (%s)", d.ProductKey, d.Name),
					"Scopes:   " + scopes(d.ScopeLevels),
					"About:    " + desc,
					"",
				},
				Headers: attrHeaders, Rows: attrRows(d), Names: []string{d.ProductKey},
			})
		},
	}
}

// product reads one product's detail.
func (a *App) product(cmd *cobra.Command, key string) (*emma.ProductDetail, error) {
	c, _, err := a.client(cmd.Context())
	if err != nil {
		return nil, err
	}
	return c.Products().Get(cmd.Context(), key)
}

var attrHeaders = []string{"ATTRIBUTE", "TYPE", "REQUIRED", "PRICE", "DEFAULT", "CONSTRAINTS"}

func attrRows(d *emma.ProductDetail) [][]string {
	rows := make([][]string, 0, len(d.Attributes))
	for _, at := range d.Attributes {
		def := ""
		if at.DefaultValue != nil {
			def = fmt.Sprint(at.DefaultValue)
		}
		rows = append(rows, []string{
			at.AttributeKey, at.ValueType, yesNo(at.IsMandatory),
			yesNo(at.IsPriceDefining != nil && *at.IsPriceDefining), def, planfile.Constraints(at),
		})
	}
	return rows
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func (a *App) productSchemaCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "schema KEY",
		Short: "Print the JSON Schema of a product's attributes",
		Long: `Print the JSON Schema (2020-12) of a product's attributes: the object a plan
file line holds under attributes. It is built from the attribute definitions:
type, title, default, permitted values (enum), range, maximum length; the
mandatory attributes are required. x-emma-price-defining marks the attributes
whose value changes the price.

-o json or -o yaml prints the schema; the table lists the attributes;
-o name prints the attribute keys.`,
		Example: `  emma product schema virtual-machine -o json > vm.schema.json`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			d, err := a.product(cmd, args[0])
			if err != nil {
				return err
			}
			keys := make([]string, 0, len(d.Attributes))
			for _, at := range d.Attributes {
				keys = append(keys, at.AttributeKey)
			}
			return a.render(output.View{Data: planfile.Schema(d), Headers: attrHeaders, Rows: attrRows(d), Names: keys})
		},
	}
}

type shapesFlags struct {
	attributes []string
	where      []string
	pageFlags
}

func (a *App) productShapesCmd() *cobra.Command {
	var f shapesFlags
	cmd := &cobra.Command{
		Use:   "shapes KEY",
		Short: "List the valid combinations of a product's attributes",
		Long: `List the valid combinations (shapes) of some of a product's attributes in
your project, for example the cpuCount and ramSizeMb pairs a virtual machine
can have. Saves nothing; needs MANAGE.

--attribute names the attributes to combine (repeatable, at most 8); by
default, the product's price-defining numeric attributes (sizes), else its
price-defining ones. --where KEY=VALUE keeps the shapes with that value
(repeatable; VALUE as in --set).

-o name prints each shape as KEY=VALUE,KEY=VALUE.`,
		Example: `  emma product shapes virtual-machine -a cpuCount -a ramSizeMb
  emma product shapes virtual-machine -a cpuCount -a ramSizeMb --where cpuCount=2 -o json`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error { return a.shapes(cmd, args[0], f) },
	}
	cmd.Flags().StringArrayVarP(&f.attributes, "attribute", "a", nil, "attribute to combine (repeatable; default: the price-defining sizes)")
	cmd.Flags().StringArrayVar(&f.where, "where", nil, "KEY=VALUE: keep the shapes with this value (repeatable)")
	f.bind(cmd)
	return cmd
}

func (a *App) shapes(cmd *cobra.Command, key string, f shapesFlags) error {
	pr, err := f.request()
	if err != nil {
		return err
	}
	line := a.newID()
	var selections []broker.KeyedAttributeValue
	for _, w := range f.where {
		k, raw, ok := strings.Cut(w, "=")
		if !ok || k == "" {
			return exitcode.Usagef("--where %q: want KEY=VALUE", w)
		}
		v, err := planfile.ParseValue(raw)
		if err != nil {
			return exitcode.Usagef("--where %s: %v", k, err)
		}
		selections = append(selections, broker.KeyedAttributeValue{AttributeKey: k, EphemeralId: line, Value: v})
	}
	c, _, err := a.client(cmd.Context())
	if err != nil {
		return err
	}
	attrs := f.attributes
	if len(attrs) == 0 {
		d, err := c.Products().Get(cmd.Context(), key)
		if err != nil {
			return err
		}
		if attrs = shapeAttributes(d); len(attrs) == 0 {
			return exitcode.Usagef("product %q has no price-defining attributes: name the attributes to combine with --attribute", key)
		}
	}
	pg, rows, err := a.combinations(cmd, c, key, attrs, line, selections, pr)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(pg.Content))
	for _, s := range pg.Content {
		var pairs []string
		for _, v := range s.Values {
			pairs = append(pairs, fmt.Sprintf("%s=%v", v.AttributeKey, v.Value))
		}
		names = append(names, strings.Join(pairs, ","))
	}
	headers := make([]string, len(attrs))
	for i, at := range attrs {
		headers[i] = strings.ToUpper(at)
	}
	return a.render(output.View{
		Data:    output.NewList(pg.Content, pg.Number, pg.Size, int64(pg.TotalElements)),
		Headers: headers, Rows: rows, Names: names,
	})
}

// combinations reads one page of the combinations of key's attrs on the
// line, narrowed by selections, and their table rows (a column per attr).
func (a *App) combinations(cmd *cobra.Command, c *emma.Client, key string, attrs []string, line uuid.UUID,
	selections []broker.KeyedAttributeValue, pr emma.PageRequest,
) (*emma.CombinationPage, [][]string, error) {
	req := emma.CombinationRequest{Products: []broker.CombinationProduct{{AttributeKeys: attrs, EphemeralId: line, ProductKey: key}}}
	if len(selections) > 0 {
		req.Selections = &selections
	}
	pg, err := c.Products().Combinations(cmd.Context(), req, pr)
	if err != nil {
		return nil, nil, err
	}
	rows := make([][]string, 0, len(pg.Content))
	for _, s := range pg.Content {
		row := make([]string, len(attrs))
		for _, v := range s.Values {
			if i := slices.Index(attrs, v.AttributeKey); i >= 0 {
				row[i] = fmt.Sprint(v.Value)
			}
		}
		rows = append(rows, row)
	}
	return pg, rows, nil
}

// maxShapeAttributes is how many attributes the broker combines at most.
const maxShapeAttributes = 8

// shapeAttributes are the attributes shapes combines by default: the
// price-defining numeric ones that are not ids (sizes such as cpuCount and
// ramSizeMb, not templateId), else the price-defining ones; at most
// maxShapeAttributes.
func shapeAttributes(d *emma.ProductDetail) []string {
	var numeric, priced []string
	for _, at := range d.Attributes {
		if at.IsPriceDefining == nil || !*at.IsPriceDefining {
			continue
		}
		priced = append(priced, at.AttributeKey)
		if (at.ValueType == "integer" || at.ValueType == "number") && !strings.HasSuffix(at.AttributeKey, "Id") {
			numeric = append(numeric, at.AttributeKey)
		}
	}
	if len(numeric) > 0 {
		priced = numeric
	}
	return priced[:min(len(priced), maxShapeAttributes)]
}

type templateFlags struct {
	provider, location, name string
	template                 int64
	use, sets                []string
}

func (a *App) productTemplateCmd() *cobra.Command {
	var f templateFlags
	cmd := &cobra.Command{
		Use:   "template KEY",
		Short: "Print a starter plan file for a product and what it needs",
		Long: `Print a starter plan file: a CREATE line of the product with its mandatory
attributes, and a line for every product the platform says it needs to be
ordered. Save it, edit it (or override values with --set), then check it
with ` + "`emma plan check -f FILE`" + ` and order it with ` + "`emma apply -f FILE`" + `.

The platform decides the other lines (needs MANAGE; saves nothing):
  - the products created with it (a virtual machine's system volume), from
    its configuration resolution;
  - its prerequisites, closed (a machine's subnet and security group, the
    subnet's subnetwork, the subnetwork's network), from its prerequisite
    resolution. The platform looks in the project first: a prerequisite it
    finds there is linked by instance id, not created.
Each line gets the platform's ephemeralId and the links[] it states (side
and counterpart), and the values the platform settled for it (connector,
provider account, data centre carried over from the product, defaults it
derived); the rest as below. A network needs nothing: its file is one line.

--set products[LINE].attributes.KEY=VALUE sets a value in the file, LINE an
index, a productKey or * as in plan check. The values of the product's own
line are set first and sent to the platform, so what it derives from them is
filled on the other lines (a machine's compute type decides its volume's
size and disk type); the rest are set once the lines are there.

--use KEY=INSTANCE_ID (repeatable) reuses a running instance of product KEY
instead of the line the platform added: the lines that linked to it link to
the instance, and the lines only it needed (the chain above it, the members
created with it) are left out. It replaces the instance the platform chose
when it found one.

Each value is filled, in this order, from:
  1. placement: --provider and --location (a location code such as eu-west-3,
     or its id) fill connectorName (the connector the platform orders the
     provider through: digitalocean for DO, cloudstack for EMMA),
     dataCenterName (the location code) and locationId, where the product has
     them. A product with templateId also gets an OS template orderable
     there: --template ID, else the first one without a driver build
     (driverProfile NONE), else the first; it fills templateId and
     driverProfile.
  2. the name attribute: --name, else KEY-xxxxxx (random); --name also names
     the plan.
  3. the compute type: placed, a --set providerComputeType fills the
     cpuType, cpuCount and ramSizeMb that type fixes (as emma product types
     lists them) unless --set gives them.
  4. the attribute's default.
  5. otherwise a placeholder "<required: TYPE>", which plan check, plan create
     and apply refuse to send until it is replaced.
A product that takes an SSH key (customerKey) gets a placeholder for it
unless --set names customerKey or sshKeyId: the platform refuses a machine
without one. Every subnetwork line the template creates gets an
addressSpace placeholder: plan check accepts a subnetwork without one, but
Hetzner refuses it once ordered.
Without --provider and --location nothing is placed. Optional attributes are
left out; the table output lists the product's in its head comment.

Address a line in --set by its productKey (products[subnet].attributes.cidr)
or index; products[*].attributes.KEY sets KEY on every line that has it.

The table output is commented YAML: its head lists each line, what it is
for and its open values; -o yaml and -o json print the same document
without comments; -o name prints the product key.`,
		Example: `  emma product template network --name my-net > net.yaml
  emma product template virtual-machine --provider HETZNER --location hel1 --name web \
    --set 'products[virtual-machine].attributes.providerComputeType=cx23' > vm.yaml
  emma plan check -f vm.yaml --set 'products[*].attributes.providerAccountId=ACCOUNT_ID' \
    --set 'products[subnet].attributes.cidr=10.20.0.0/24'
  emma product template virtual-machine --provider HETZNER --location hel1 --use subnet=INSTANCE_ID`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error { return a.template(cmd, args[0], f) },
	}
	fl := cmd.Flags()
	fl.StringVar(&f.provider, "provider", "", "provider code of the location, for example AWS (with --location)")
	fl.StringVar(&f.location, "location", "", "location code or id at --provider, for example eu-west-3")
	fl.Int64Var(&f.template, "template", 0, "OS template id at the location (default: the first orderable one)")
	fl.StringVar(&f.name, "name", "", "plan and instance name (default KEY-xxxxxx); the other lines are NAME-THEIRKEY")
	fl.StringArrayVar(&f.sets, "set", nil, "products[LINE].attributes.KEY=VALUE: set a value; one of the product's line is sent to the\nplatform, which resolves the other lines from it (repeatable; LINE as in plan check)")
	fl.StringArrayVar(&f.use, "use", nil, "KEY=INSTANCE_ID: link to this running instance of product KEY instead of creating it (repeatable)")
	cmd.MarkFlagsRequiredTogether("provider", "location")
	return cmd
}

func (a *App) template(cmd *cobra.Command, key string, f templateFlags) error {
	if f.template != 0 && f.location == "" {
		return exitcode.Usagef("--template needs --provider and --location")
	}
	use, err := parseUse(f.use)
	if err != nil {
		return err
	}
	c, _, err := a.client(cmd.Context())
	if err != nil {
		return err
	}
	ctx := cmd.Context()
	d, err := c.Products().Get(ctx, key)
	if err != nil {
		return err
	}
	in := planfile.TemplateInput{Product: d, Name: f.name, ID: a.newID()}
	if in.Name == "" {
		in.Name = key + "-" + a.suffix()
	}
	if f.location != "" {
		locs, err := c.Products().Locations(ctx)
		if err != nil {
			return err
		}
		if in.Location, err = pickLocation(locs, f.provider, f.location); err != nil {
			return err
		}
		in.Connector = lookup.Connector(ctx, c, in.Location.ProviderCode)
		if planfile.HasTemplate(d) {
			tpls, err := c.Products().Templates(ctx, in.Location.ProviderCode, in.Location.Code)
			if err != nil {
				return err
			}
			if in.Template, err = pickTemplate(tpls, f.template, in.Location); err != nil {
				return err
			}
		}
	}
	file := planfile.Template(in)
	for _, s := range f.sets {
		if _, err := file.Set(s, true); err != nil {
			return exitcode.Usagef("%v", err)
		}
	}
	if err := a.fillShape(cmd, c, file, d, in.Location); err != nil {
		return err
	}
	if err := a.topology(cmd, file, use); err != nil {
		return err
	}
	if err := a.fillAccount(cmd, c, file); err != nil {
		return err
	}
	requireKey(file, d)
	requireAddressSpace(file)
	for _, s := range f.sets {
		if _, err := file.Set(s, false); err != nil {
			return exitcode.Usagef("%v", err)
		}
	}
	if a.format != output.Table {
		return a.render(output.View{Data: file, Names: []string{d.ProductKey}})
	}
	b, err := file.Commented()
	if err != nil {
		return err
	}
	_, err = a.IO.Out.Write(b)
	return err
}

// parseUse reads the --use KEY=INSTANCE_ID flags.
func parseUse(flags []string) (map[string]uuid.UUID, error) {
	use := map[string]uuid.UUID{}
	for _, u := range flags {
		k, v, ok := strings.Cut(u, "=")
		id, err := uuid.Parse(strings.TrimSpace(v))
		if !ok || k == "" || err != nil {
			return nil, exitcode.Usagef("--use %q: want KEY=INSTANCE_ID, for example subnet=00000000-0000-4000-8000-000000000000", u)
		}
		if _, dup := use[k]; dup {
			return nil, exitcode.Usagef("--use %s given twice", k)
		}
		use[k] = id
	}
	return use, nil
}

// topology asks the platform what file's product needs and adds it: the
// members created with it, its prerequisites, the details of their
// products, and each --use instance, checked to be of its product.
func (a *App) topology(cmd *cobra.Command, file *planfile.File, use map[string]uuid.UUID) error {
	ctx := cmd.Context()
	c, _, err := a.client(ctx)
	if err != nil {
		return err
	}
	cfg, err := c.ResolveConfiguration(ctx, file.ConfigurationRequest())
	if err != nil {
		return err
	}
	prq, err := c.ResolvePrerequisites(ctx, file.PrerequisiteRequest(cfg))
	if err != nil {
		return err
	}
	t := planfile.Topology{Configuration: cfg, Prerequisites: prq, Products: map[string]*emma.ProductDetail{}, Use: use}
	for _, key := range planfile.ProductKeys(cfg, prq) {
		if key == file.Products[0].ProductKey {
			continue
		}
		if t.Products[key], err = c.Products().Get(ctx, key); err != nil {
			return err
		}
	}
	for key, id := range use {
		in, err := c.Instances().Get(ctx, id)
		if err != nil {
			return err
		}
		if in.ProductKey != key {
			return exitcode.Usagef("--use %s=%s: that instance is a %s, not a %s", key, id, in.ProductKey, key)
		}
	}
	if err := file.AddTopology(t); err != nil {
		return exitcode.Usagef("%v", err)
	}
	return nil
}

// suffix is six random hex digits for a default name.
func (a *App) suffix() string {
	if a.randSuffix != nil {
		return a.randSuffix()
	}
	b := make([]byte, 3)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// pickLocation finds the location of provider whose code or id is loc.
func pickLocation(locs []emma.Location, provider, loc string) (*emma.Location, error) {
	var codes []string
	for i, l := range locs {
		if !strings.EqualFold(l.ProviderCode, provider) {
			continue
		}
		if l.Code == loc || strings.EqualFold(l.Id.String(), loc) {
			return &locs[i], nil
		}
		codes = append(codes, l.Code)
	}
	if len(codes) == 0 {
		var providers []string
		for _, l := range locs {
			if !slices.Contains(providers, l.ProviderCode) {
				providers = append(providers, l.ProviderCode)
			}
		}
		slices.Sort(providers)
		return nil, exitcode.Usagef("--provider %q has no orderable location; providers: %s", provider, strings.Join(providers, ", "))
	}
	slices.Sort(codes)
	return nil, exitcode.Usagef("--location %q is not an orderable location of %s; its locations: %s", loc, provider, strings.Join(codes, ", "))
}

// pickTemplate picks template id (0: the first without a driver build, else
// the first) from the templates orderable at loc; nil when there are none
// and none was asked for.
func pickTemplate(tpls []emma.Template, id int64, loc *emma.Location) (*emma.Template, error) {
	var match []int
	for i, t := range tpls {
		if id == 0 || t.TemplateId == id {
			match = append(match, i)
		}
	}
	if len(match) == 0 {
		if id == 0 {
			return nil, nil
		}
		var ids []string
		for _, t := range tpls {
			if s := fmt.Sprint(t.TemplateId); !slices.Contains(ids, s) {
				ids = append(ids, s)
			}
		}
		return nil, exitcode.Usagef("--template %d is not orderable at %s/%s; templates there: %s",
			id, loc.ProviderCode, loc.Code, strings.Join(ids, ", "))
	}
	for _, i := range match {
		if tpls[i].DriverProfile == "NONE" {
			return &tpls[i], nil
		}
	}
	return &tpls[match[0]], nil
}

// mint returns a new ephemeral line id.
func (a *App) newID() uuid.UUID {
	if a.mintID != nil {
		return a.mintID()
	}
	return uuid.New()
}
