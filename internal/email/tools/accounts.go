package tools

import (
	"context"
	"errors"
	"github.com/change-fabric/moose/internal/accounts/accountspage"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/change-fabric/moose/internal/accounts/fanout"
	"github.com/change-fabric/moose/internal/accounts/palette"
	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/audit"
	"github.com/change-fabric/moose/internal/email/provider"
	"github.com/change-fabric/moose/internal/mcpkit"
)

// ListAccountsIn is the email_list_accounts input.
type ListAccountsIn struct {
	// Account narrows the listing; see Refs. Omitted or "all" lists every account.
	Account fanout.Refs `json:"account,omitempty"`
}

// AccountOut is one connected account (R1 and R6 fields). It never carries a
// token.
type AccountOut struct {
	AccountID   string     `json:"account_id"`
	Provider    string     `json:"provider"`
	Address     string     `json:"address"`
	DisplayName string     `json:"display_name,omitempty"`
	Groups      []string   `json:"groups,omitempty"`
	IsDefault   bool       `json:"is_default"`
	ColorIndex  int        `json:"color_index"`
	ColorHex    string     `json:"color_hex"`
	ColorName   string     `json:"color_name"` // the preset name, or "Custom"
	Status      string     `json:"status"`
	LastSyncAt  *time.Time `json:"last_sync_at,omitempty"`
	LastError   string     `json:"last_error,omitempty"`
	SendEnabled bool       `json:"send_enabled"`
	// The cap fields appear only while sending is enabled; they mean nothing
	// otherwise.
	HourlyCap    *int                  `json:"hourly_cap,omitempty"`
	SentThisHour *int                  `json:"sent_this_hour,omitempty"`
	Capabilities provider.Capabilities `json:"capabilities"`
	// Services lists what the account granted: "mail", "calendar".
	Services []string `json:"services"`
	// ServiceErrors names each service the provider refuses while the account
	// itself works, and why; the owner fixes it with Reconnect.
	ServiceErrors map[string]string `json:"service_errors,omitempty"`
}

// ListAccountsOut is the email_list_accounts output.
type ListAccountsOut struct {
	Accounts []AccountOut `json:"accounts"`
}

func (d Deps) registerListAccounts(s *sdk.Server) {
	mcpkit.AddTool(s, &sdk.Tool{
		Name: ToolListAccounts,
		Description: "List the connected email accounts: address, status, whether sending is enabled and, when it is, " +
			"the hourly send cap and sends this hour, plus what the provider supports. service_errors names a service, such as calendar, that needs the owner to press Reconnect while mail still works. " +
			"Sending is off until the owner enables it per account, with email_account_enable_send or " + accountspage.At(d.AccountsURL) + ", approved by passkey either way. " +
			"Pass account (an id or exact address, \"group:<tag>\", or a list) to look at some accounts.",
		InputSchema: &jsonschema.Schema{
			Type:       "object",
			Properties: map[string]*jsonschema.Schema{"account": fanout.RefsSchema(fanout.RefsHelp)},
		},
	}, mcpkit.ReadOnly(), func(ctx context.Context, req *sdk.CallToolRequest, in ListAccountsIn) (*sdk.CallToolResult, ListAccountsOut, error) {
		audit.FromContext(ctx).SetAction(ToolListAccounts, "", "")
		owner := d.owner(req)
		if owner == "" {
			return mcpkit.ErrorResult(ctx, "unauthorized", "no signed-in owner for this request"), ListAccountsOut{}, nil
		}
		accts, err := d.Store.ListAccounts(ctx, owner)
		if err != nil {
			return mcpkit.ErrorResult(ctx, "internal", "could not list accounts"), ListAccountsOut{}, nil
		}
		picked, err := resolveMail(store.Connected(accts), in.Account)
		if err != nil {
			return resolveError(ctx, err), ListAccountsOut{}, nil
		}
		// An enable approval the owner has tapped since the last call lands now.
		picked = d.applyPendingEnables(ctx, picked)
		out := ListAccountsOut{Accounts: make([]AccountOut, 0, len(picked))}
		for _, a := range picked {
			ao, err := d.accountOut(ctx, a)
			if err != nil {
				return mcpkit.ErrorResult(ctx, "internal", "could not read the send counter"), ListAccountsOut{}, nil
			}
			out.Accounts = append(out.Accounts, ao)
		}
		return nil, out, nil
	})
}

// resolveError maps a Resolve failure to a tool error.
func resolveError(ctx context.Context, err error) *sdk.CallToolResult {
	var nf *fanout.NotFoundError
	var amb *fanout.AmbiguousError
	var nm *notMailError
	switch {
	case errors.As(err, &nf):
		return mcpkit.ErrorResult(ctx, "account_not_found", nf.Error())
	case errors.As(err, &amb):
		return mcpkit.ErrorResult(ctx, "ambiguous_account", amb.Error())
	case errors.As(err, &nm):
		return mcpkit.ErrorResult(ctx, "mail_not_available", nm.Error())
	}
	return mcpkit.ErrorResult(ctx, "internal", "could not resolve the account")
}

// isResolveErr reports whether resolveError has a specific answer for err.
func isResolveErr(err error) bool {
	var nf *fanout.NotFoundError
	var amb *fanout.AmbiguousError
	var nm *notMailError
	return errors.As(err, &nf) || errors.As(err, &amb) || errors.As(err, &nm)
}

func (d Deps) accountOut(ctx context.Context, a store.Account) (AccountOut, error) {
	sent, err := d.Store.HourlyCount(ctx, a.ID, d.Now())
	if err != nil {
		return AccountOut{}, err
	}
	return accountOut(a, sent), nil
}

func accountOut(a store.Account, sent int) AccountOut {
	c := palette.Resolve(a.Color, a.Pattern, a.ColorIndex)
	groups := a.Groups
	if groups == nil {
		groups = []string{}
	}
	out := AccountOut{
		AccountID: a.ID, Provider: a.Provider, Address: a.Address, DisplayName: a.DisplayName,
		Groups: groups, IsDefault: a.IsDefault, ColorIndex: a.ColorIndex, ColorHex: c.Hex, ColorName: c.Name, Status: a.Status,
		LastSyncAt: a.LastSyncAt, LastError: a.LastError, SendEnabled: a.SendEnabled, Capabilities: a.Caps, Services: a.ServiceNames(),
		ServiceErrors: a.ServiceErrors(),
	}
	if store.Failing(a) {
		// Stored ok so calls keep trying it, but its last call failed.
		out.Status = store.StatusError
	}
	if a.SendEnabled {
		cap := a.HourlyCap
		out.HourlyCap, out.SentThisHour = &cap, &sent
	}
	return out
}
