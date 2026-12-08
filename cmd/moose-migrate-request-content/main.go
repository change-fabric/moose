// Command moose-migrate-request-content seals the content that approval
// requests written before Deploy 1 still hold in the clear (A13, P0-3).
//
// Before Deploy 1 the approver kept each request's canonical payload (recipients,
// from address, calendar title, description, location, attendees) unsealed in
// the request row. From Deploy 1 on every writer keeps only hashes and metadata
// there and seals the content into a history row. This command moves the old
// rows over: it seals each legacy row's content into its history content row
// (or drops the content when the request is already past
// approver.history.content_days) and rewrites the row without it, with a write
// conditional on the row's version. It also writes the history metadata and
// owner queue rows the old rows lack.
//
// It is idempotent. --dry-run counts the legacy rows and writes nothing. After
// the migration pass it waits out a drain window (30 minutes by default, longer
// than the 15 minute receipt life and the 5 minute challenge life, so no
// pre-Deploy-1 Lambda instance can still be writing) and then re-scans the whole
// table. It exits non-zero if any legacy content remains; run it again.
//
// Run it after Deploy 1, with the same environment as moose-approver
// (MOOSE_CONFIG, MOOSE_DYNAMO_TABLE, the KMS key id):
//
//	moose-migrate-request-content --dry-run
//	moose-migrate-request-content
//
// Rolling back to a pre-redesign approver binary after Deploy 1 is unsupported:
// those binaries read Request.Payload, which rows created after Deploy 1 no
// longer carry. Roll forward instead.
package main

import (
	"context"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/kms"

	"github.com/change-fabric/moose/internal/accounts/envelope"
	estore "github.com/change-fabric/moose/internal/accounts/store"
	emaildynamo "github.com/change-fabric/moose/internal/accounts/store/dynamo"
	emailsqlite "github.com/change-fabric/moose/internal/accounts/store/sqlite"
	"github.com/change-fabric/moose/internal/approver/store"
	"github.com/change-fabric/moose/internal/config"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

const name = "moose-migrate-request-content"

func main() {
	dry := flag.Bool("dry-run", false, "count the legacy rows and write nothing")
	drain := flag.Duration("drain", store.DrainWindow, "how long to wait before the re-scan; 0 skips the wait and the re-scan (local use only)")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println(name, version)
		return
	}
	ctx := context.Background()
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		die(err)
	}
	st, err := openStore(ctx, cfg)
	if err != nil {
		die(err)
	}
	defer st.Close()
	if err := run(ctx, st, *dry, *drain, nil, os.Stdout); err != nil {
		die(err)
	}
}

func die(err error) {
	fmt.Fprintln(os.Stderr, name+":", err)
	os.Exit(1)
}

// run migrates, drains and re-scans, printing what it did to w.
func run(ctx context.Context, st *store.Store, dry bool, drain time.Duration, wait func(context.Context, time.Duration) error, w io.Writer) error {
	if !dry && drain > 0 {
		fmt.Fprintf(w, "migrating, then waiting %s before the re-scan\n", drain)
	}
	rep, err := st.RunMigration(ctx, store.MigrateOptions{DryRun: dry, Drain: drain, Wait: wait})
	verb := "sealed"
	if dry {
		verb = "would seal"
	}
	fmt.Fprintf(w, "scanned %d request rows: %d held unsealed content; %s %d, dropped %d past content_days\n",
		rep.Scanned, rep.Legacy, verb, rep.Sealed, rep.Dropped)
	if dry {
		fmt.Fprintln(w, "dry run, nothing written")
		return err
	}
	if err != nil {
		return err
	}
	if drain > 0 {
		fmt.Fprintln(w, "re-scan after the drain window found no legacy content")
	} else {
		fmt.Fprintln(w, "no re-scan: the drain window was skipped, so a straggling old instance is not ruled out")
	}
	return nil
}

func openStore(ctx context.Context, cfg config.Config) (*store.Store, error) {
	a := cfg.Approver
	if a == nil {
		return nil, errors.New("the approver: section is required")
	}
	var awsCfg *aws.Config
	needAWS := func() (aws.Config, error) {
		if awsCfg == nil {
			c, err := awsconfig.LoadDefaultConfig(ctx)
			if err != nil {
				return aws.Config{}, fmt.Errorf("aws config: %w", err)
			}
			awsCfg = &c
		}
		return *awsCfg, nil
	}
	var backend estore.Backend
	switch cfg.Store.Kind {
	case config.StoreSQLite:
		if dir := filepath.Dir(cfg.Store.SQLitePath); dir != "" {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return nil, fmt.Errorf("store: create %s: %w", dir, err)
			}
		}
		b, err := emailsqlite.Open(ctx, cfg.Store.SQLitePath)
		if err != nil {
			return nil, err
		}
		backend = b
	case config.StoreDynamo:
		ac, err := needAWS()
		if err != nil {
			return nil, err
		}
		backend = emaildynamo.New(dynamodb.NewFromConfig(ac), cfg.Store.DynamoTable)
	default:
		return nil, fmt.Errorf("store: unknown kind %q", cfg.Store.Kind)
	}
	var seal envelope.Sealer
	switch {
	case a.KMSKeyID != "":
		ac, err := needAWS()
		if err != nil {
			_ = backend.Close()
			return nil, err
		}
		seal = envelope.NewKMS(kms.NewFromConfig(ac), a.KMSKeyID)
	case a.DevKey != "":
		key, err := base64.StdEncoding.DecodeString(a.DevKey)
		if err == nil {
			seal, err = envelope.NewLocal(key)
		}
		if err != nil {
			_ = backend.Close()
			return nil, fmt.Errorf("MOOSE_APPROVER_DEV_KEY: %w", err)
		}
	default:
		_ = backend.Close()
		return nil, errors.New("approver.kms_key_id (or MOOSE_APPROVER_DEV_KEY in dev) is required to seal content")
	}
	return store.New(backend, seal).WithRetention(a.History.ContentRetention(), a.History.MetadataRetention()), nil
}
