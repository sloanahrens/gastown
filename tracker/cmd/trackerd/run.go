package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/steveyegge/gastown/tracker/api"
	"github.com/steveyegge/gastown/tracker/server"
	"github.com/steveyegge/gastown/tracker/store"
)

const (
	defaultListen   = "127.0.0.1:7433"
	shutdownTimeout = 10 * time.Second
	headerTimeout   = 10 * time.Second
)

// run is trackerd. Serving first migrates a database that is behind this binary
// (startSchema), so a start can change the schema with no operator step. ready, when non-nil, is called with the listening address
// once the server accepts connections (tests use it to find a port 0 listener).
// The DSN holds a password: it is read from the environment only and never
// written to output or to an error.
func run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer, ready func(net.Addr)) error {
	fs := flag.NewFlagSet("trackerd", flag.ContinueOnError)
	fs.SetOutput(stderr)
	listen := fs.String("listen", defaultListen, "loopback address to serve on")
	migrate := fs.Bool("migrate", false, "bring the schema up to date, then exit")
	issueFor := fs.String("issue-token", "", "create a token for this actor, then exit (needs -token-file)")
	scopeFlag := fs.String("scope", string(api.ScopeSeat), "scope of an issued token: seat, admin for the daemon and operators, or proxy for a writer on others' behalf")
	tokenFile := fs.String("token-file", "", "file to write an issued token to, mode 0600, created exclusively")
	reapEvery := fs.Duration("reap-every", time.Hour, "how often the wisp reaper runs a pass; 0 turns it off")
	maxAge := fs.Duration("reap-max-age", store.DefaultReapMaxAge, "close an open wisp created longer ago than this")
	purgeAge := fs.Duration("reap-purge-age", store.DefaultReapPurgeAge, "delete a closed wisp closed longer ago than this")
	drain := fs.Duration("drain", 5*time.Second, "after SIGTERM, keep answering with keep-alives off for this long before shutting down; 0 turns it off")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if (*issueFor == "") != (*tokenFile == "") {
		return errors.New("-issue-token and -token-file go together")
	}
	scope := api.Scope(*scopeFlag)
	if !scope.Valid() {
		return fmt.Errorf("-scope must be seat, admin or proxy, got %q", *scopeFlag)
	}
	if *reapEvery < 0 || *maxAge <= 0 || *purgeAge <= 0 {
		return errors.New("-reap-every must not be negative, and -reap-max-age and -reap-purge-age must be positive")
	}
	if *drain < 0 {
		return errors.New("-drain must not be negative")
	}
	if err := server.RequireLoopback(*listen); err != nil {
		return err
	}
	dsn := getenv("TRACKER_DSN")
	if dsn == "" {
		return errors.New("TRACKER_DSN is not set (a Postgres connection string)")
	}

	cfg, err := poolConfig(dsn)
	if err != nil {
		return err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return errBadDSN
	}
	defer pool.Close()
	pg := store.NewPostgres(pool)

	switch {
	case *migrate:
		if err := store.Migrate(ctx, pool); err != nil {
			return err
		}
		level, err := store.CurrentLevel(ctx, pool)
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "schema at level %d\n", level)
		return nil
	case *issueFor != "":
		return issueToken(ctx, pg, *issueFor, scope, *tokenFile, stdout)
	}

	err = startSchema(ctx, stderr, store.SchemaLevel(),
		func(ctx context.Context) (int, error) { return store.CurrentLevel(ctx, pool) },
		func(ctx context.Context, level int) (int, error) { return store.NonAdditiveAbove(ctx, pool, level) },
		func(ctx context.Context) error { return store.Migrate(ctx, pool) })
	if err != nil {
		return err
	}
	srv := server.New(serverConfig(pg, log.New(stderr, "trackerd: ", log.LstdFlags), *maxAge, *purgeAge))
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	// The reaper is stopped and joined before the pool closes, so no pass
	// runs against a closed database.
	reapCtx, stopReaper := context.WithCancel(ctx)
	reaped := srv.StartReaper(reapCtx, *reapEvery)
	defer func() {
		stopReaper()
		<-reaped
	}()
	httpSrv := &http.Server{Handler: srv.Handler(), ReadHeaderTimeout: headerTimeout}
	done := make(chan error, 1)
	go func() { done <- httpSrv.Serve(ln) }()
	if ready != nil {
		ready(ln.Addr())
	}
	select {
	case err := <-done:
		return fmt.Errorf("serve: %w", err)
	case <-ctx.Done():
	}
	return stopServing(ctx, httpSrv, done, *drain, time.After)
}

// drainer is the part of an http.Server that stopServing drives.
type drainer interface {
	SetKeepAlivesEnabled(bool)
	Shutdown(context.Context) error
}

// stopServing ends a serve whose context has ended. Keep-alives go off first, so
// each connection closes after its reply, and the listener keeps answering for
// drain: a Service can still send connections to a pod being replaced. Then
// Shutdown. wait returns a channel that fires after a delay (time.After in
// production). A serve error during the drain is returned at once.
func stopServing(ctx context.Context, srv drainer, done <-chan error, drain time.Duration, wait func(time.Duration) <-chan time.Time) error {
	srv.SetKeepAlivesEnabled(false)
	if drain > 0 {
		select {
		case err := <-done:
			return fmt.Errorf("serve: %w", err)
		case <-wait(drain):
		}
	}
	shutCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutCtx); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	if err := <-done; !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve: %w", err)
	}
	return nil
}

// serverConfig is the config run serves with: pg for the routes, auth and
// health, the schema levels this binary serves, and the wisp ages. run calls
// it, so a test of it reads the levels run really passes the server.
func serverConfig(pg *store.Postgres, logger server.Logger, maxAge, purgeAge time.Duration) server.Config {
	return server.Config{
		Store: pg, Auth: pg, Health: pg,
		SchemaLevel: store.SchemaLevel(), MinClientLevel: store.MinClientLevel(),
		Log:  logger,
		Reap: store.ReapPolicy{MaxAge: maxAge, PurgeAge: purgeAge},
	}
}

// schemaStartup decides the serve path for a database at level, for a binary that
// needs want. Behind is migrated. Ahead is served only when nonAdditive counts 0
// versions above want; it is asked only then, since the count reads the marker column.
func schemaStartup(ctx context.Context, level, want int, nonAdditive func(context.Context, int) (int, error)) (migrate bool, err error) {
	if level <= want {
		return level < want, nil
	}
	n, err := nonAdditive(ctx, want)
	if err != nil {
		return false, fmt.Errorf("count schema versions above %d that are not additive: %w", want, err)
	}
	if n > 0 {
		return false, fmt.Errorf("database is at schema level %d, this binary needs %d, and %d of the versions above %d are not additive; run a trackerd that knows them", level, want, n, want)
	}
	return false, nil
}

// startSchema brings the database to want before anything is served, or serves
// it as it is when it is ahead with only additive versions above want. A roll
// replaces only the image, so the new trackerd is what has to apply its own
// migrations. migrate is store.Migrate, which holds an advisory lock, so two
// starts do not collide.
func startSchema(ctx context.Context, stderr io.Writer, want int, current func(context.Context) (int, error), nonAdditive func(context.Context, int) (int, error), migrate func(context.Context) error) error {
	level, err := current(ctx)
	if err != nil {
		return err
	}
	behind, err := schemaStartup(ctx, level, want, nonAdditive)
	if level > want && err == nil {
		fmt.Fprintf(stderr, "trackerd: serving schema level %d with a binary at %d: every version above %d is additive\n", level, want, want)
	}
	if err != nil || !behind {
		return err
	}
	if err := migrate(ctx); err != nil {
		return fmt.Errorf("migrate schema from level %d to %d: %w", level, want, err)
	}
	fmt.Fprintf(stderr, "trackerd: migrated schema from level %d to %d\n", level, want)
	return nil
}

// tokenIssuer is what issueToken needs of the store.
type tokenIssuer interface {
	IssueTokenScoped(ctx context.Context, actor string, scope api.Scope, expires *time.Time) (string, error)
}

// issueToken creates a token and writes it to path (0600, exclusive, so an
// existing file is never overwritten). The token is never printed.
func issueToken(ctx context.Context, pg tokenIssuer, actor string, scope api.Scope, path string, stdout io.Writer) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // G304: path is the operator's own flag
	if err != nil {
		return fmt.Errorf("token file: %w", err)
	}
	token, err := pg.IssueTokenScoped(ctx, actor, scope, nil)
	if err == nil {
		_, err = f.WriteString(token + "\n")
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(path)
		return fmt.Errorf("issue token: %w", err)
	}
	fmt.Fprintf(stdout, "%s token for %s written to %s\n", scope, actor, path)
	return nil
}
