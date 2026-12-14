// Command ksc syncs users and groups from Keycloak into other systems.
//
//	ksc -config ksc.yaml            # one run, apply changes
//	ksc -config ksc.yaml -dry-run   # one run, only print the plan
//	ksc -config ksc.yaml -interval 15m
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"ksc/internal/auth"
	"ksc/internal/config"
	"ksc/internal/connector"
	"ksc/internal/connector/outline"
	"ksc/internal/connector/scim"
	"ksc/internal/engine"
	"ksc/internal/keycloak"
)

// version is set at build time by release builds (-X main.version=...).
var version = "dev"

// connectors is the plug-in registry: target `type` -> factory.
// A new connector is a new package plus one line here.
var connectors = map[string]connector.Factory{
	"scim":    scim.New,
	"outline": outline.New,
}

func main() {
	configPath := flag.String("config", "ksc.yaml", "path to the config file")
	dryRun := flag.Bool("dry-run", false, "print the plan without changing anything")
	interval := flag.Duration("interval", 0, "repeat every interval (e.g. 15m); 0 runs once")
	only := flag.String("target", "", "sync only the target with this name")
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Println("ksc", version)
		return
	}

	log := slog.New(slog.NewTextHandler(os.Stdout, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, log, *configPath, *dryRun, *interval, *only); err != nil {
		log.Error("ksc failed", "err", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, log *slog.Logger, configPath string, dryRun bool, interval time.Duration, only string) error {
	cfg, err := config.Load(configPath)
	if err != nil {
		return err
	}
	httpClient := &http.Client{Timeout: 30 * time.Second}

	secret, err := config.Env(cfg.Keycloak.ClientSecretEnv)
	if err != nil {
		return err
	}
	kc := &keycloak.Client{BaseURL: cfg.Keycloak.URL, Realm: cfg.Keycloak.Realm,
		ClientID: cfg.Keycloak.ClientID, ClientSecret: secret, HTTP: httpClient}

	var targets []target
	for _, t := range cfg.Targets {
		if only != "" && t.Name != only {
			continue
		}
		tg, err := build(t, httpClient)
		if err != nil {
			return err
		}
		targets = append(targets, tg)
	}
	if len(targets) == 0 {
		return fmt.Errorf("no target named %q", only)
	}

	for {
		err := once(ctx, log, kc, targets, dryRun)
		if interval == 0 {
			return err
		}
		if err != nil {
			log.Error("sync run failed, retrying next interval", "err", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(interval):
		}
	}
}

type target struct {
	name  string
	conn  connector.Connector
	scope engine.Scope
}

func build(t config.Target, httpClient *http.Client) (target, error) {
	factory, ok := connectors[t.Type]
	if !ok {
		return target{}, fmt.Errorf("target %q: unknown type %q", t.Name, t.Type)
	}
	var tokens auth.TokenSource
	if t.OAuth2 != nil {
		secret, err := config.Env(t.OAuth2.ClientSecretEnv)
		if err != nil {
			return target{}, fmt.Errorf("target %q: %w", t.Name, err)
		}
		tokens = &auth.ClientCredentials{TokenURL: t.OAuth2.TokenURL, ClientID: t.OAuth2.ClientID,
			ClientSecret: secret, Scope: t.OAuth2.Scope, HTTP: httpClient}
	} else {
		token, err := config.Env(t.TokenEnv)
		if err != nil {
			return target{}, fmt.Errorf("target %q: %w", t.Name, err)
		}
		tokens = auth.Static(token)
	}
	conn, err := factory(connector.Settings{URL: t.URL, Auth: tokens, HTTP: httpClient, DecodeOptions: t.DecodeOptions})
	if err != nil {
		return target{}, fmt.Errorf("target %q: %w", t.Name, err)
	}
	scope := engine.Scope{
		UserGroups:        t.Users.Groups,
		DeactivateMissing: t.Users.DeactivateMissing,
		Ignore:            t.Users.Ignore,
	}
	if t.Groups != nil {
		scope.SyncGroups = true
		scope.GroupPrefix = t.Groups.Prefix
		scope.StripPrefix = t.Groups.StripPrefix
		scope.GroupAttribute = t.Groups.Attribute.Name
		scope.GroupAttributeValue = t.Groups.Attribute.Value
	}
	return target{name: t.Name, conn: conn, scope: scope}, nil
}

// once reads Keycloak once and syncs every target. A failing target does not
// stop the others.
func once(ctx context.Context, log *slog.Logger, kc *keycloak.Client, targets []target, dryRun bool) error {
	dir, err := kc.Read(ctx)
	if err != nil {
		return err
	}
	log.Info("read keycloak", "users", len(dir.Users), "groups", len(dir.Groups))

	var errs []error
	for _, t := range targets {
		tlog := log.With("target", t.name)
		plan, err := engine.Build(ctx, dir, t.conn, t.scope)
		if err != nil {
			errs = append(errs, fmt.Errorf("target %s: %w", t.name, err))
			tlog.Error("plan failed", "err", err)
			continue
		}
		for _, n := range plan.Notes {
			tlog.Info("note", "msg", n)
		}
		tlog.Info("plan", "changes", len(plan.Ops), "dryRun", dryRun)
		if dryRun {
			for _, op := range plan.Ops {
				tlog.Info("would " + op.String())
			}
			continue
		}
		err = engine.Apply(ctx, t.conn, plan, func(op engine.Op, err error) {
			if err != nil {
				tlog.Error(op.String(), "err", err)
			} else {
				tlog.Info(op.String())
			}
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("target %s: %w", t.name, err))
		}
	}
	return errors.Join(errs...)
}
