// Command moose-migrate-colors writes a stored hex colour and pattern onto
// every account that still has only the legacy ColorIndex (A15). The hex is the
// legacy palette entry for that index and the pattern is the legacy overlay
// rule, so every account looks exactly as it did before.
//
// It is idempotent: an account that already has a colour and a pattern is left
// alone, and a second run changes nothing. --dry-run prints what a real run
// would change and writes nothing. The store is chosen from the same
// environment as moose-email (MOOSE_STORE and friends); the owners to migrate
// are named with --owner, repeatable, because the store has no owner listing.
//
//	moose-migrate-colors --owner patrick --dry-run
//	moose-migrate-colors --owner patrick
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"

	"github.com/change-fabric/moose/internal/accounts/palette"
	"github.com/change-fabric/moose/internal/accounts/store"
	emaildynamo "github.com/change-fabric/moose/internal/accounts/store/dynamo"
	emailsqlite "github.com/change-fabric/moose/internal/accounts/store/sqlite"
	"github.com/change-fabric/moose/internal/config"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

const name = "moose-migrate-colors"

type owners []string

func (o *owners) String() string     { return strings.Join(*o, ",") }
func (o *owners) Set(v string) error { *o = append(*o, v); return nil }

func main() {
	var own owners
	flag.Var(&own, "owner", "owner to migrate (repeatable)")
	dry := flag.Bool("dry-run", false, "print the changes and write nothing")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println(name, version)
		return
	}
	if len(own) == 0 {
		fmt.Fprintln(os.Stderr, name+": name at least one --owner")
		os.Exit(2)
	}
	ctx := context.Background()
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		fmt.Fprintln(os.Stderr, name+":", err)
		os.Exit(1)
	}
	st, err := openStore(ctx, cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, name+":", err)
		os.Exit(1)
	}
	if _, err := migrate(ctx, st, own, *dry, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, name+":", err)
		os.Exit(1)
	}
}

// Report counts what a run changed (or, in a dry run, would change).
type Report struct {
	Migrated, Skipped int
}

// migrate fills the stored colour and pattern of every account of each owner
// that lacks them. It reads nothing but the account rows and writes only the
// two display fields, never a credential.
func migrate(ctx context.Context, st store.Store, owners []string, dry bool, w io.Writer) (Report, error) {
	var rep Report
	var errs []error
	for _, owner := range owners {
		accts, err := st.ListAccounts(ctx, owner)
		if err != nil {
			errs = append(errs, fmt.Errorf("list accounts of %s: %w", owner, err))
			continue
		}
		for _, a := range accts {
			if a.Color != "" && a.Pattern != "" {
				rep.Skipped++
				continue
			}
			patch := store.AccountPatch{}
			color, pattern := a.Color, a.Pattern
			if color == "" {
				color = palette.LegacyAt(a.ColorIndex).Hex
				patch.Color = store.Ptr(color)
			}
			if pattern == "" {
				pattern = palette.LegacyPattern(a.ColorIndex)
				patch.Pattern = store.Ptr(pattern)
			}
			verb := "migrated"
			if dry {
				verb = "would migrate"
			} else if err := st.UpdateAccount(ctx, owner, a.ID, patch); err != nil {
				errs = append(errs, fmt.Errorf("update %s %s: %w", owner, a.ID, err))
				continue
			}
			rep.Migrated++
			fmt.Fprintf(w, "%s %s %s (color_index %d) -> %s %s\n", verb, owner, a.Address, a.ColorIndex, color, pattern)
		}
	}
	tail := ""
	if dry {
		tail = " (dry run, nothing written)"
	}
	fmt.Fprintf(w, "%d to migrate, %d already done%s\n", rep.Migrated, rep.Skipped, tail)
	return rep, errors.Join(errs...)
}

func openStore(ctx context.Context, cfg config.Config) (store.Store, error) {
	switch cfg.Store.Kind {
	case config.StoreSQLite:
		if dir := filepath.Dir(cfg.Store.SQLitePath); dir != "" {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return nil, fmt.Errorf("store: create %s: %w", dir, err)
			}
		}
		return emailsqlite.OpenStore(ctx, cfg.Store.SQLitePath)
	case config.StoreDynamo:
		ac, err := awsconfig.LoadDefaultConfig(ctx)
		if err != nil {
			return nil, fmt.Errorf("aws config: %w", err)
		}
		return emaildynamo.NewStore(dynamodb.NewFromConfig(aws.Config(ac)), cfg.Store.DynamoTable), nil
	}
	return nil, fmt.Errorf("store: unknown kind %q", cfg.Store.Kind)
}
