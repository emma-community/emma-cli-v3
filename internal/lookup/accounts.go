// Package lookup answers the questions a plan file leaves open that the
// platform has no direct read for yet: which provider account a project
// orders through, and which machines at which places are the cheapest. Each
// lookup is a few documented broker calls; they are meant to move into the
// SDK (see each function).
package lookup

import (
	"context"
	"fmt"
	"slices"

	"github.com/google/uuid"

	emma "github.com/emma-community/emma-go-sdk-v3"
	"github.com/emma-community/emma-go-sdk-v3/gen/broker"
)

// Attribute keys the lookups read and write.
const (
	AttrConnector       = "connectorName"
	AttrProviderAccount = "providerAccountId"
	// accountProduct is the product whose line the account lookup resolves:
	// every orderable connector sells machines, and the broker assigns a
	// machine line its account (ProviderAccountAssigner).
	accountProduct = "virtual-machine"
)

// ProviderAccount is the provider account (or the candidates) a project
// orders through one connector.
type ProviderAccount struct {
	ProviderCode  string `json:"providerCode"`
	ConnectorName string `json:"connectorName"`
	// AccountRequired is false where the connector orders without a
	// provider account; it then has no account.
	AccountRequired bool `json:"accountRequired"`
	// ProviderAccountID is the account the platform derived: the group's
	// only connected account for the connector. Empty when there are
	// several (ProviderAccountIDs lists them) or none.
	ProviderAccountID string `json:"providerAccountId,omitempty"`
	// ProviderAccountIDs are the accounts an order may name: the derived
	// one, or every candidate when there are several.
	ProviderAccountIDs []string `json:"providerAccountIds"`
}

// Providers lists the providers the client's project orders through (GET
// {project}/orderable-providers). Needs MANAGE.
//
// SDK: v0.1.0 has no wrapper for this route; it should become
// Client.OrderableProviders.
func Providers(ctx context.Context, c *emma.Client) ([]broker.OrderableProvider, error) {
	var out []broker.OrderableProvider
	err := c.InScope(ctx, func(s emma.Scope) error {
		r, err := c.Gen().Broker().ListOrderableProvidersAtProjectWithResponse(ctx, s.CompanyID, s.ProjectGroupID, s.ProjectID, nil)
		if err != nil {
			return err
		}
		if r.JSON200 == nil {
			return emma.NewAPIError(r.HTTPResponse, r.Body)
		}
		out = r.JSON200.Providers
		return nil
	})
	return out, err
}

// ProviderAccounts lists, per connector the client's project orders
// through, the provider account an order there uses. There is no read of
// a project's accounts on the gateway: the accounts come from one
// configuration resolution with a virtual-machine line per connector, only
// its connectorName fixed. The platform derives the account where the
// group has one, and leaves it open with the candidates where it has
// several. Saves nothing. Needs MANAGE.
//
// SDK: should become Client.ProviderAccounts, kept behind that one call so
// it can switch to a direct read once the broker lists accounts on
// orderable-providers (research 24, ask A).
func ProviderAccounts(ctx context.Context, c *emma.Client, newID func() uuid.UUID) ([]ProviderAccount, error) {
	providers, err := Providers(ctx, c)
	if err != nil {
		return nil, err
	}
	var out []ProviderAccount
	var connectors []string
	for _, p := range providers {
		for _, conn := range p.ConnectorNames {
			out = append(out, ProviderAccount{ProviderCode: p.ProviderCode, ConnectorName: conn, AccountRequired: p.AccountRequired,
				ProviderAccountIDs: []string{}})
			if p.AccountRequired {
				connectors = append(connectors, conn)
			}
		}
	}
	accounts, err := AccountsFor(ctx, c, connectors, newID)
	if err != nil {
		return nil, err
	}
	for i, a := range out {
		if ids, ok := accounts[a.ConnectorName]; ok {
			out[i].ProviderAccountIDs = ids.IDs
			if ids.Derived {
				out[i].ProviderAccountID = ids.IDs[0]
			}
		}
	}
	return out, nil
}

// Accounts are the provider accounts of one connector: the one the
// platform derived, or the candidates.
type Accounts struct {
	IDs []string
	// Derived reports whether the platform settled the one account.
	Derived bool
}

// AccountsFor resolves the provider accounts of each connector with one
// configuration resolution (a virtual-machine line per connector, only
// connectorName fixed). A connector the answer says nothing about is left
// out. Saves nothing. Needs MANAGE.
func AccountsFor(ctx context.Context, c *emma.Client, connectors []string, newID func() uuid.UUID) (map[string]Accounts, error) {
	out := map[string]Accounts{}
	if len(connectors) == 0 {
		return out, nil
	}
	req := emma.ConfigurationRequest{}
	var attrs []broker.SuppliedAttributeValue
	byLine := map[uuid.UUID]string{}
	for _, conn := range connectors {
		id := newID()
		byLine[id] = conn
		req.Products = append(req.Products, broker.RequestedProduct{EphemeralId: id, ProductKey: accountProduct})
		attrs = append(attrs, broker.SuppliedAttributeValue{AttributeKey: AttrConnector, EphemeralId: id, Mode: broker.FIXED, Value: conn})
	}
	req.Attributes = &attrs
	cfg, err := c.ResolveConfiguration(ctx, req)
	if err != nil {
		return nil, err
	}
	for _, r := range slices.Concat(cfg.AutoResolvedAttributes, cfg.ResolvedByUserAttributes) {
		conn, ok := byLine[r.EphemeralId]
		if !ok || r.AttributeKey != AttrProviderAccount || r.Value == nil {
			continue
		}
		out[conn] = Accounts{IDs: []string{fmt.Sprint(r.Value)}, Derived: true}
	}
	for _, o := range cfg.OpenAttributes {
		conn, ok := byLine[o.EphemeralId]
		if !ok || o.AttributeKey != AttrProviderAccount {
			continue
		}
		if _, done := out[conn]; done {
			continue
		}
		ids := []string{}
		if o.PermittedValues != nil {
			ids = append(ids, *o.PermittedValues...)
		}
		out[conn] = Accounts{IDs: ids}
	}
	return out, nil
}
