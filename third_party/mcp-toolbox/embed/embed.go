// Copyright 2026 Retail Cortex
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

// Package embed runs MCP Toolbox for Databases inside Blitz's own process
// (spec_046_databases): a pruned copy of Toolbox (third_party/mcp-toolbox)
// with only the databases Blitz offers (Postgres, AlloyDB, SQLite with
// sqlite-vec, BigQuery), its config parser (config.go, taken from
// Toolbox's cmd/internal), and Start, which serves one config's tools as
// MCP over an in-memory pipe for Blitz's MCP client.
//
// Toolbox's command line isn't used: its signal handling, its version
// check (a call home) and its global OpenTelemetry setup would act on
// Blitz's process; here none of them runs.
package embed

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
	"sync"

	"github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/log"
	"github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/resources"
	"github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/server"
	"github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/telemetry"
	"github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/tools"
	"github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/util"

	// The databases Blitz offers: their sources and tools register
	// themselves (Toolbox's cmd/internal/imports.go imports every one).
	_ "github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/sources/alloydbpg"
	_ "github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/sources/bigquery"
	_ "github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/sources/postgres"
	_ "github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/sources/sqlite"
	_ "github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/tools/alloydbainl"
	_ "github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/tools/bigquery/bigqueryanalyzecontribution"
	_ "github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/tools/bigquery/bigqueryexecutesql"
	_ "github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/tools/bigquery/bigqueryforecast"
	_ "github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/tools/bigquery/bigquerygetdatasetinfo"
	_ "github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/tools/bigquery/bigquerygettableinfo"
	_ "github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/tools/bigquery/bigquerylistdatasetids"
	_ "github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/tools/bigquery/bigquerylisttableids"
	_ "github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/tools/bigquery/bigquerysearchcatalog"
	_ "github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/tools/bigquery/bigquerysql"
	_ "github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/tools/postgres/postgresdatabaseoverview"
	_ "github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/tools/postgres/postgresexecutesql"
	_ "github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/tools/postgres/postgresgetcolumncardinality"
	_ "github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/tools/postgres/postgreslistactivequeries"
	_ "github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/tools/postgres/postgreslistavailableextensions"
	_ "github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/tools/postgres/postgreslistdatabasestats"
	_ "github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/tools/postgres/postgreslistindexes"
	_ "github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/tools/postgres/postgreslistinstalledextensions"
	_ "github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/tools/postgres/postgreslistlocks"
	_ "github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/tools/postgres/postgreslistpgsettings"
	_ "github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/tools/postgres/postgreslistpublicationtables"
	_ "github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/tools/postgres/postgreslistquerystats"
	_ "github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/tools/postgres/postgreslistroles"
	_ "github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/tools/postgres/postgreslistschemas"
	_ "github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/tools/postgres/postgreslistsequences"
	_ "github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/tools/postgres/postgresliststoredprocedure"
	_ "github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/tools/postgres/postgreslisttables"
	_ "github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/tools/postgres/postgreslisttablespaces"
	_ "github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/tools/postgres/postgreslisttablestats"
	_ "github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/tools/postgres/postgreslisttriggers"
	_ "github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/tools/postgres/postgreslistviews"
	_ "github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/tools/postgres/postgreslongrunningtransactions"
	_ "github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/tools/postgres/postgresreplicationstats"
	_ "github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/tools/postgres/postgressql"
	_ "github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/tools/sqlite/sqliteexecutesql"
	_ "github.com/retail-cortex/blitz/third_party/mcp-toolbox/internal/tools/sqlite/sqlitesql"
)

// Version is the Toolbox release this copy was taken from (VERSION, which
// tools/update_toolbox.sh writes; a test holds them equal).
const Version = "1.14.0"

// Load reads and merges files (Toolbox's YAML: sources, tools, groups),
// filling each ${NAME} (or ${NAME:default}) from env alone, never from the
// process's environment: Blitz puts secrets there. A ${NAME} with no value
// and no default is an error, naming it.
func Load(ctx context.Context, files []string, env map[string]string) (Config, error) {
	return LoadWith(ctx, files, env, nil)
}

// LoadWith is Load with each file's text given to rewrite first, before
// its ${NAME}s are filled (nil: as it is). Blitz resolves a connection's
// relative paths there, against the folder it belongs to, not the
// service's working directory.
func LoadWith(ctx context.Context, files []string, env map[string]string, rewrite func(file string, raw []byte) ([]byte, error)) (Config, error) {
	if len(files) == 0 {
		return Config{}, errors.New("no database files")
	}
	vars := make(map[string]string, len(env))
	for k, v := range env {
		vars[k] = v
	}
	if rewrite == nil {
		rewrite = func(_ string, raw []byte) ([]byte, error) { return raw, nil }
	}
	p := &ConfigParser{EnvVars: vars}
	cfg, err := p.loadRewritten(ctx, files, rewrite)
	if err != nil {
		return cfg, err
	}
	markReads(cfg)
	return cfg, nil
}

// loadRewritten is Toolbox's LoadAndMergeConfigs (config.go, kept as
// upstream wrote it) with each file's text rewritten before it's parsed.
func (p *ConfigParser) loadRewritten(ctx context.Context, files []string, rewrite func(string, []byte) ([]byte, error)) (Config, error) {
	var configs []Config
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			return Config{}, fmt.Errorf("unable to read config file at %q: %w", f, err)
		}
		if raw, err = rewrite(f, raw); err != nil {
			return Config{}, fmt.Errorf("%s: %w", filepath.Base(f), err)
		}
		abs, err := filepath.Abs(f)
		if err != nil {
			abs = f
		}
		c, err := p.ParseConfig(context.WithValue(ctx, resources.BaseDirKey, filepath.Dir(abs)), raw)
		if err != nil {
			return Config{}, fmt.Errorf("unable to parse config file at %q: %w", f, err)
		}
		configs = append(configs, c)
	}
	if len(configs) == 1 {
		return configs[0], nil
	}
	merged, err := mergeConfigs(configs...)
	if err != nil {
		return Config{}, fmt.Errorf("unable to merge config files: %w", err)
	}
	return merged, nil
}

// markReads marks the custom SQL tools whose statement only reads, and
// that don't say, read-only (readOnlyHint): Toolbox takes an unmarked one
// for a write, hiding it on a read-only source.
func markReads(cfg Config) {
	yes := true
	for name, tc := range cfg.Tools {
		rv := reflect.ValueOf(tc)
		if rv.Kind() != reflect.Struct {
			continue
		}
		stmt, ann := rv.FieldByName("Statement"), rv.FieldByName("Annotations")
		if stmt.Kind() != reflect.String || ann.Kind() != reflect.Pointer || !ann.IsNil() || !ReadsOnly(stmt.String()) {
			continue
		}
		cp := reflect.New(rv.Type()).Elem()
		cp.Set(rv)
		cp.FieldByName("Annotations").Set(reflect.ValueOf(&tools.ToolAnnotations{ReadOnlyHint: &yes}))
		cfg.Tools[name] = cp.Interface().(tools.ToolConfig)
	}
}

var (
	// readVerbs start a statement that reads.
	readVerbs = map[string]bool{"select": true, "with": true, "explain": true, "show": true, "pragma": true, "values": true, "describe": true, "table": true}
	// writeWords in a statement may make it write (WITH … DELETE).
	writeWords = regexp.MustCompile(`(?i)\b(insert|update|delete|merge|upsert|create|drop|alter|truncate|grant|revoke|copy|call|vacuum|attach|detach|reindex|into)\b`)
	// writeCalls are functions that write or act though a SELECT calls
	// them (Postgres's sequences, large objects, backends, dblink).
	writeCalls = regexp.MustCompile(`(?i)\b(setval|nextval|pg_terminate_backend|pg_cancel_backend|pg_reload_conf|pg_rotate_logfile|lo_\w+|dblink_exec|dblink_send_query|set_config|pg_advisory_lock\w*|pg_switch_wal|pg_promote)\s*\(`)
	// pragmaSet is a PRAGMA that sets its value (PRAGMA x = 1); the call
	// form, PRAGMA table_info(t), is mostly a read and isn't counted.
	pragmaSet = regexp.MustCompile(`(?i)^\s*pragma\s+[\w.]+\s*=`)
	// pragmaCall is a PRAGMA's call form, PRAGMA x(v): a write but for
	// the pragmas that only read (readPragmas; security review
	// databases#2: PRAGMA user_version(7) passed).
	pragmaCall  = regexp.MustCompile(`(?i)^\s*pragma\s+(?:\w+\.)?(\w+)\s*\(`)
	readPragmas = map[string]bool{"table_info": true, "table_xinfo": true, "table_list": true, "index_list": true, "index_info": true, "index_xinfo": true, "foreign_key_list": true, "foreign_key_check": true, "integrity_check": true, "quick_check": true, "collation_list": true, "compile_options": true, "database_list": true, "function_list": true, "module_list": true, "pragma_list": true}
	sqlComment  = regexp.MustCompile(`(?s)--[^\n]*|/\*.*?\*/`)
)

// ReadsOnly says whether a SQL statement only reads: it starts with
// SELECT, WITH, EXPLAIN, SHOW, PRAGMA, VALUES, DESCRIBE or TABLE, and has
// no word that writes, no call to a function that writes or acts (setval,
// pg_terminate_backend, lo_unlink, dblink_exec, …) and is no PRAGMA that
// sets a value. It's a hint, not a guard: a read-only source is
// what stops writes. Studio's readsOnly (apps/desktop/web connectorForm.ts)
// is a copy for a statement being typed, tested on the same table: change
// both together.
func ReadsOnly(statement string) bool {
	s := sqlComment.ReplaceAllString(statement, " ")
	words := strings.Fields(strings.ToLower(strings.TrimLeft(strings.TrimSpace(s), "(")))
	if m := pragmaCall.FindStringSubmatch(s); m != nil && !readPragmas[strings.ToLower(m[1])] {
		return false
	}
	return len(words) > 0 && readVerbs[strings.TrimRight(words[0], ";")] && !writeWords.MatchString(s) &&
		!writeCalls.MatchString(s) && !pragmaSet.MatchString(s)
}

// ReadOnlySources are cfg's sources that can't write, by name: SQLite,
// Postgres and AlloyDB with readOnly (the database refuses a write), and
// BigQuery with writeMode blocked (or readOnly).
func ReadOnlySources(cfg Config) []string {
	var out []string
	for name, sc := range cfg.Sources {
		if sourceReadOnly(sc) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// ReadOnlyTools are cfg's tools on a read-only source (ReadOnlySources),
// by name: whatever they say they do, they can't change the database.
func ReadOnlyTools(cfg Config) []string {
	ro := map[string]bool{}
	for _, s := range ReadOnlySources(cfg) {
		ro[s] = true
	}
	var out []string
	for name, tc := range cfg.Tools {
		if src := field(tc, "Source"); src.Kind() == reflect.String && ro[src.String()] {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// sourceReadOnly says whether a source's settings make it read-only.
func sourceReadOnly(sc any) bool {
	if wm := field(sc, "WriteMode"); wm.Kind() == reflect.String { // BigQuery
		switch wm.String() {
		case "blocked":
			return true
		case "":
			ro := field(sc, "ReadOnly")
			return ro.Kind() == reflect.Pointer && !ro.IsNil() && ro.Elem().Bool()
		}
		return false
	}
	ro := field(sc, "ReadOnly")
	return ro.Kind() == reflect.Bool && ro.Bool()
}

// field is a config struct's field by name; the zero Value when it has
// none.
func field(v any, name string) reflect.Value {
	rv := reflect.Indirect(reflect.ValueOf(v))
	if rv.Kind() != reflect.Struct {
		return reflect.Value{}
	}
	return rv.FieldByName(name)
}

// Session is a running Toolbox server's MCP connection: what the client
// writes goes to the server, and what the server answers is read. Close
// stops the server and closes its database connections.
type Session struct {
	r     *io.PipeReader // the server's answers
	w     *io.PipeWriter // the client's requests
	stop  context.CancelFunc
	srv   *server.Server
	done  chan struct{}
	err   error
	close sync.Once
}

// Read reads the server's MCP messages.
func (s *Session) Read(p []byte) (int, error) { return s.r.Read(p) }

// Write sends the server MCP messages.
func (s *Session) Write(p []byte) (int, error) { return s.w.Write(p) }

// Close stops the server: its MCP session ends and its sources'
// connections close.
func (s *Session) Close() error {
	s.close.Do(func() {
		_ = s.w.Close()
		s.stop()
		_ = s.srv.Shutdown(context.Background())
		<-s.done
		s.srv.Close()
		_ = s.r.Close()
	})
	if errors.Is(s.err, context.Canceled) || errors.Is(s.err, io.EOF) {
		return nil
	}
	return s.err
}

// withUserAgent is ctx with the user agent Toolbox's sources name Blitz
// by; some can't start without one (BigQuery's client: "unable to
// retrieve user agent").
func withUserAgent(ctx context.Context) context.Context {
	return util.WithUserAgent(ctx, "blitz (mcp-toolbox "+Version+")")
}

var (
	// startMu protects server.NewServer and its protocol initialization from concurrent writes.
	startMu sync.Mutex
)

// Start initializes cfg's sources (connecting to each: a database that
// can't be reached is the error) and tools, and serves them as MCP over
// the returned Session, until Close or ctx is done. Toolbox's log goes to
// logOut (nil: discarded).
func Start(ctx context.Context, cfg Config, logOut io.Writer) (*Session, error) {
	if logOut == nil {
		logOut = io.Discard
	}
	logger, err := log.NewLogger("standard", "warn", logOut, logOut)
	if err != nil {
		return nil, fmt.Errorf("toolbox's logger: %w", err)
	}
	ctx, stop := context.WithCancel(ctx)
	ctx = util.WithLogger(ctx, logger)
	ctx = withUserAgent(ctx)
	inst, err := telemetry.CreateTelemetryInstrumentation(Version)
	if err != nil {
		stop()
		return nil, fmt.Errorf("toolbox's instrumentation: %w", err)
	}
	ctx = util.WithInstrumentation(ctx, inst)
	startMu.Lock()
	srv, err := server.NewServer(ctx, server.ServerConfig{
		Version:                 Version,
		SourceConfigs:           cfg.Sources,
		AuthServiceConfigs:      cfg.AuthServices,
		EmbeddingModelConfigs:   cfg.EmbeddingModels,
		ToolConfigs:             cfg.Tools,
		PromptConfigs:           cfg.Prompts,
		ResourceConfigs:         cfg.Resources,
		ResourceTemplateConfigs: cfg.ResourceTemplates,
		GroupConfigs:            cfg.Groups,
		Stdio:                   true,
	})
	startMu.Unlock()
	if err != nil {
		stop()
		return nil, err
	}
	clientR, clientW := io.Pipe() // client → server
	serverR, serverW := io.Pipe() // server → client
	s := &Session{r: serverR, w: clientW, stop: stop, srv: srv, done: make(chan struct{})}
	go func() {
		defer close(s.done)
		defer func() {
			if p := recover(); p != nil {
				s.err = fmt.Errorf("toolbox stopped: %v", p)
				fmt.Fprintf(logOut, "toolbox stopped: %v\n%s", p, debug.Stack())
			}
			// The client reads why it stopped, not a bare end of stream.
			closing := io.EOF
			if s.err != nil {
				closing = s.err
			}
			_ = serverW.CloseWithError(closing)
		}()
		s.err = srv.ServeStdio(ctx, clientR, serverW)
	}()
	return s, nil
}
