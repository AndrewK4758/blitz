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

package server

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/enterprise"
	"github.com/retail-cortex/blitz/pkg/i18n"
	"github.com/retail-cortex/blitz/pkg/secrets"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
)

// enterpriseConn is the service's connection to the organization's
// service (spec_053_enterprise §3): one client for the address in the
// settings, registered so the models renew through it too, and one
// sign-in at a time.
type enterpriseConn struct {
	mu sync.Mutex
	c  *enterprise.Client
	// helperMu makes setting a clone's credential helper one step at a
	// time (setHelper).
	helperMu sync.Mutex
	// signingIn holds a token while a sign-in runs (beginSignIn).
	signingIn chan struct{}
	slotOnce  sync.Once
	// stop ends the catalog's loop for c; kick asks it to fetch now (a
	// sign-in, a connection); wg tracks the catalog, syncs, and syncPersonal
	// goroutines waited on by stopCatalog.
	wgMu    sync.Mutex
	stopped bool
	bgCtx   context.Context
	stop    func()
	kick    chan struct{}
	wg      workGroup
	// refreshMu makes one fetch of the catalog and the policy at a time:
	// the loop's and RefreshEnterprise's write the same files.
	refreshMu sync.Mutex
	// personalMu makes one sync of the person's own assets at a time.
	personalMu sync.Mutex
	// retry is how long the loop waits after the stream fails, before
	// asking again; idle, how often it looks for a sign-in (tests shorten
	// them).
	retry, idle time.Duration
	// gitHelper replaces the credential helper Git runs (tests).
	gitHelper string
	// syncs are the organization workspaces kept in step; syncEvery how
	// often it looks for clones to keep, syncQuiet and syncPoll the
	// syncers' (tests shorten them).
	syncs                          orgSyncs
	syncEvery, syncQuiet, syncPoll time.Duration
	// HTTP is what the calls go through (tests set it); nil for the
	// default client.
	http *http.Client
	// orgFor is each folder's last answer from OrgWorkspaceFor, kept for
	// when the service doesn't answer (a Viewer's clone stays read-only).
	orgForMu sync.Mutex
	orgFor   map[string][2]string
}

// discoverTimeout bounds checking an address.
const discoverTimeout = 15 * time.Second

// enterpriseClient is the client for the settings' address, nil when
// there's none.
func (s *Server) enterpriseClient() (*enterprise.Client, error) {
	cfg, err := config.Load(s.configDir)
	if err != nil {
		return nil, err
	}
	return s.enterpriseFor(cfg.Enterprise.URL)
}

func (s *Server) enterpriseFor(raw string) (*enterprise.Client, error) {
	if raw == "" {
		return nil, nil
	}
	u, err := enterprise.Normalize(raw)
	if err != nil {
		return nil, err
	}
	s.ent.mu.Lock()
	defer s.ent.mu.Unlock()
	if s.ent.c == nil || s.ent.c.URL() != u {
		s.ent.stopCatalog()
		s.ent.c = enterprise.New(u, secrets.Default(s.configDir), enterprise.Options{HTTP: s.ent.http, Client: "blitz " + s.version,
			BrandingDir: config.EnterpriseDir(s.configDir, u)})
		enterprise.Register(s.ent.c)
		s.startCatalog(s.ent.c)
	}
	return s.ent.c, nil
}

// startCatalog keeps the organization's catalog current for c while it's
// the connection (spec_053_enterprise EN-32): fetched once signed in,
// again on each version its service's stream announces, and on the
// policy's refresh while the stream is down; open workspaces load each
// change. Called with s.ent.mu held.
func (s *Server) startCatalog(c *enterprise.Client) {
	ctx, cancel := context.WithCancel(context.Background())
	kick := make(chan struct{}, 1)
	s.ent.kick = kick
	retry, idle := s.ent.retry, s.ent.idle
	if retry == 0 {
		retry = 30 * time.Second
	}
	if idle == 0 {
		idle = time.Minute
	}
	dir := s.brandingDir(c)
	syncKick := make(chan struct{}, 1)
	s.ent.syncs.kick = syncKick
	s.ent.wgMu.Lock()
	s.ent.stopped = false
	s.ent.bgCtx = ctx
	s.ent.stop = cancel
	s.ent.wg.Go("enterprise-syncs", func() { s.runSyncs(ctx, c, syncKick) })
	s.ent.wg.Go("enterprise-catalog", func() {
		wait := func(d time.Duration) bool {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-ctx.Done():
				return false
			case <-kick:
			case <-t.C:
			}
			return true
		}
		refresh := func() time.Duration {
			m, _, _ := s.refreshOrg(ctx, c, dir)
			// Without a catalog there's no policy, and the organization's
			// models wait for one: asked for again soon.
			if m == nil {
				return retry
			}
			every := 15 * time.Minute
			if d, err := time.ParseDuration(m.Policy.Refresh); err == nil && d > 0 {
				every = d
			}
			return every
		}
		for ctx.Err() == nil {
			if !c.Status().SignedIn {
				if !wait(idle) {
					return
				}
				continue
			}
			every := refresh()
			// Each version the stream announces is fetched as it comes,
			// and the policy's refresh fetches again even while it's up:
			// a stream that stays open but says nothing (to a replica on
			// its way out, say) never keeps Blitz on what it has. One
			// that ends or can't start is tried again later.
			wctx, stop := context.WithTimeout(ctx, every)
			err := c.WatchCatalog(wctx, func() { refresh() })
			due := wctx.Err() != nil
			stop()
			if err != nil && !due && ctx.Err() == nil {
				if !wait(min(retry, every)) {
					return
				}
			}
		}
	})
	s.ent.wgMu.Unlock()
}

// refreshOrg fetches the organization's catalog and the person's own
// policy into dir (EN-32, EN-38), one fetch at a time, and tells the open
// workspaces when either changed. Its error is the catalog's or the
// policy's, logged too.
func (s *Server) refreshOrg(ctx context.Context, c *enterprise.Client, dir string) (*enterprise.Manifest, bool, error) {
	s.ent.refreshMu.Lock()
	defer s.ent.refreshMu.Unlock()
	m, changed, catErr := c.RefreshCatalog(ctx, dir)
	if catErr != nil && ctx.Err() == nil {
		slog.Warn("the organization's catalog", "error", catErr)
	}
	// The person's own policy, with why each setting is what it is and
	// their rules and guardrails (EN-38), from a service that serves one;
	// the catalog's stands from one that doesn't.
	polChanged, polErr := c.RefreshPolicy(ctx, dir)
	if errors.Is(polErr, enterprise.ErrNoPolicyAPI) {
		polErr = nil
	}
	if polErr != nil && ctx.Err() == nil {
		slog.Warn("the organization's policy", "error", polErr)
	}
	changed = changed || polChanged
	if changed {
		configService{s}.changed(ctx, "", "")
	}
	if polErr == nil && c.Status().SignedIn {
		s.ent.wgMu.Lock()
		if !s.ent.stopped {
			pctx := s.ent.bgCtx
			if pctx == nil {
				pctx = context.WithoutCancel(ctx)
			}
			s.ent.wg.Go("enterprise-sync-personal", func() { s.syncPersonal(pctx, c, dir) })
		}
		s.ent.wgMu.Unlock()
	}
	return m, changed, errors.Join(catErr, polErr)
}

// syncPersonal syncs the person's own assets under ~/.blitz with the
// organization's service (spec_053 EN-93), one sync at a time, and tells
// the open workspaces when it brought any in.
func (s *Server) syncPersonal(ctx context.Context, c *enterprise.Client, dir string) {
	if !s.ent.personalMu.TryLock() {
		return // one is going: it reads the same
	}
	defer s.ent.personalMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	rep, err := enterprise.SyncPersonal(ctx, c, config.ConfigDir(s.configDir), filepath.Join(dir, "personal.json"))
	if err != nil && !errors.Is(err, enterprise.ErrNoPolicyAPI) && ctx.Err() == nil {
		if ref, ok := errors.AsType[*enterprise.Refusal](err); !ok || ref.Status != http.StatusNotFound {
			slog.Warn("syncing your own agents, skills and workflows with your organization", "error", err)
		}
	}
	if len(rep.Sent)+len(rep.Received)+len(rep.Removed)+len(rep.Conflicts) > 0 {
		slog.Info("your own agents, skills and workflows synced with your organization", "sent", rep.Sent, "received", rep.Received, "removed", rep.Removed, "conflicts", rep.Conflicts)
	}
	if len(rep.Received)+len(rep.Removed) > 0 {
		configService{s}.changed(ctx, "", "")
	}
}

// stopCatalog ends the catalog's loop and any personal sync, if running, and
// waits for them. Called with mu held.
func (e *enterpriseConn) stopCatalog() {
	e.wgMu.Lock()
	e.stopped = true
	stop := e.stop
	e.stop = nil
	e.bgCtx = nil
	e.wgMu.Unlock()
	if stop != nil {
		stop()
	}
	e.wg.Wait()
}

// kickCatalog asks the catalog's loop to fetch now, and the syncs to look
// again for clones to keep in step.
func (e *enterpriseConn) kickCatalog() {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, k := range []chan struct{}{e.kick, e.syncs.kick} {
		if k != nil {
			select {
			case k <- struct{}{}:
			default:
			}
		}
	}
}

// enterpriseState is c's state; with check, after asking the service.
func (s *Server) enterpriseState(ctx context.Context, c *enterprise.Client, check bool) *pb.EnterpriseState {
	if c == nil {
		return &pb.EnterpriseState{}
	}
	st := c.Status()
	out := &pb.EnterpriseState{Url: st.URL, SignedIn: st.SignedIn, TermsVersion: st.Terms, Managed: config.Managed()}
	if cfg, err := config.Load(s.configDir); err == nil && cfg.Org.Active() {
		out.Policy, out.OwnProviders = policyState(cfg.Org)
	}
	info := st.Info
	if check {
		cctx, cancel := context.WithTimeout(ctx, discoverTimeout)
		defer cancel()
		out.Checked = true
		fresh, err := enterprise.Discover(cctx, s.ent.httpClient(), st.URL)
		if err != nil {
			out.Error = err.Error()
		} else {
			out.Reachable, info = true, fresh
		}
	}
	out.Name, out.Version, out.Capabilities = info.Name, info.Version, info.Capabilities
	if st.SignedIn {
		out.Email, out.PersonName, out.Roles = st.Person.Email, st.Person.Name, st.Person.Roles
		if !st.Renews.IsZero() {
			out.RenewsUnix = st.Renews.Unix()
		}
	}
	return out
}

func (e *enterpriseConn) httpClient() *http.Client {
	if e.http != nil {
		return e.http
	}
	return enterprise.HTTPClient()
}

func (h configService) GetEnterprise(ctx context.Context, r req[pb.GetEnterpriseRequest]) (*connect.Response[pb.GetEnterpriseResponse], error) {
	c, err := h.s.enterpriseClient()
	if err != nil {
		return nil, invalid(err)
	}
	return ok(&pb.GetEnterpriseResponse{State: h.s.enterpriseState(ctx, c, r.Msg.Check)})
}

// RefreshEnterprise fetches the catalog and the policy now (EN-38a).
func (h configService) RefreshEnterprise(ctx context.Context, _ req[pb.RefreshEnterpriseRequest]) (*connect.Response[pb.RefreshEnterpriseResponse], error) {
	c, _, err := h.s.orgClient()
	if err != nil {
		return nil, err
	}
	if !c.Status().SignedIn {
		return nil, apiError(connect.CodeUnauthenticated, "NOT_SIGNED_IN", errors.New("sign in to your organization's service first"))
	}
	_, changed, err := h.s.refreshOrg(ctx, c, h.s.brandingDir(c))
	if err != nil {
		return nil, enterpriseError(err)
	}
	return ok(&pb.RefreshEnterpriseResponse{State: h.s.enterpriseState(ctx, c, false), Changed: changed})
}

// GetConnectorConsent says which shared connectors query as the person,
// whether they've allowed it, and where (EN-76).
func (h configService) GetConnectorConsent(ctx context.Context, _ req[pb.GetConnectorConsentRequest]) (*connect.Response[pb.GetConnectorConsentResponse], error) {
	c, _, err := h.s.orgClient()
	if err != nil {
		return nil, err
	}
	list, err := c.SharedConnectors(ctx)
	if err != nil {
		return nil, enterpriseError(err)
	}
	out := &pb.GetConnectorConsentResponse{}
	for _, sc := range list {
		if sc.Auth == enterprise.SharedAsPerson {
			out.Connectors = append(out.Connectors, sc.Name)
		}
	}
	if len(out.Connectors) == 0 {
		return ok(out)
	}
	u, done, err := c.ConnectorConsent(ctx)
	if errors.Is(err, enterprise.ErrNoConsent) {
		return ok(out)
	}
	if err != nil {
		return nil, enterpriseError(err)
	}
	out.Url, out.Consented = u, done
	return ok(out)
}

// RevokeConnectorConsent forgets the person's consent (EN-76).
func (h configService) RevokeConnectorConsent(ctx context.Context, _ req[pb.RevokeConnectorConsentRequest]) (*connect.Response[pb.RevokeConnectorConsentResponse], error) {
	c, _, err := h.s.orgClient()
	if err != nil {
		return nil, err
	}
	if err := c.RevokeConnectorConsent(ctx); err != nil {
		return nil, enterpriseError(err)
	}
	return ok(&pb.RevokeConnectorConsentResponse{})
}

func (h configService) ConnectEnterprise(ctx context.Context, r req[pb.ConnectEnterpriseRequest]) (*connect.Response[pb.ConnectEnterpriseResponse], error) {
	if config.Managed() {
		return nil, apiError(connect.CodeFailedPrecondition, "MANAGED", config.ErrManaged)
	}
	previous, _ := h.s.enterpriseClient()
	var next *enterprise.Client
	if r.Msg.Url != "" {
		u, err := enterprise.Normalize(r.Msg.Url)
		if err != nil {
			return nil, apiError(connect.CodeInvalidArgument, "INVALID_ADDRESS", err)
		}
		cctx, cancel := context.WithTimeout(ctx, discoverTimeout)
		defer cancel()
		if _, err := enterprise.Discover(cctx, h.s.ent.httpClient(), u); err != nil {
			return nil, apiError(connect.CodeUnavailable, "UNREACHABLE", err)
		}
		r.Msg.Url = u
	}
	if previous != nil && previous.URL() != r.Msg.Url {
		// Its catalog's loop ends first, so nothing it fetches lands in
		// the folder being removed; the next connection starts afresh.
		h.s.ent.mu.Lock()
		h.s.ent.stopCatalog()
		h.s.ent.c = nil
		h.s.ent.mu.Unlock()
		// Another organization, or none: this one's session ends.
		if err := previous.SignOut(ctx); err != nil {
			slog.Warn("signing out of the organization's service", "error", err)
		}
		// And how it looked: the app is Blitz again (EN-54).
		i18n.SetAppName("")
		if err := enterprise.ForgetBranding(h.s.brandingDir(previous)); err != nil {
			slog.Warn("removing the organization's branding", "error", err)
		}
	}
	path, err := config.SetEnterpriseURL(h.s.configDir, r.Msg.Url)
	if err != nil {
		return nil, invalid(err)
	}
	if next, err = h.s.enterpriseFor(r.Msg.Url); err != nil {
		return nil, invalid(err)
	}
	h.changed(ctx, "", path)
	return ok(&pb.ConnectEnterpriseResponse{State: h.s.enterpriseState(ctx, next, r.Msg.Url != "")})
}

func (h configService) EnterpriseSignIn(ctx context.Context, r req[pb.EnterpriseSignInRequest], stream *connect.ServerStream[pb.EnterpriseSignInResponse]) error {
	c, err := h.s.enterpriseClient()
	if err != nil {
		return invalid(err)
	}
	if c == nil {
		return apiError(connect.CodeFailedPrecondition, "NOT_CONNECTED", errors.New("connect to your organization's service first"))
	}
	end, ok := h.s.ent.beginSignIn(ctx)
	if !ok {
		// As a provider's sign-in already under way (signin.go).
		return apiError(connect.CodeAlreadyExists, "SIGN_IN_RUNNING", errors.New("a sign-in to your organization is already under way"))
	}
	defer end()
	show := func(p enterprise.Prompt) { _ = stream.Send(&pb.EnterpriseSignInResponse{Url: p.URL, Code: p.Code}) }
	if r.Msg.Device {
		err = c.SignInDevice(ctx, show)
	} else {
		err = c.SignInBrowser(ctx, show, nil)
	}
	if err != nil {
		if ctx.Err() != nil {
			return connect.NewError(connect.CodeCanceled, ctx.Err())
		}
		return apiError(connect.CodeUnauthenticated, "SIGN_IN_FAILED", err)
	}
	h.changed(ctx, "", "")
	h.s.ent.kickCatalog() // the catalog, now there's a sign-in
	return stream.Send(&pb.EnterpriseSignInResponse{Done: true, State: h.s.enterpriseState(ctx, c, false)})
}

// signInWait is how long a sign-in waits for one that's ending before
// saying one is under way: a person who gave up on a sign-in and started
// again shouldn't be told the first still runs while it winds down (tests
// shorten it).
var signInWait = 2 * time.Second

// beginSignIn takes the one sign-in's place, waiting up to signInWait for
// it, and returns what gives it back; false when another sign-in holds it.
func (e *enterpriseConn) beginSignIn(ctx context.Context) (func(), bool) {
	e.slotOnce.Do(func() { e.signingIn = make(chan struct{}, 1) })
	t := time.NewTimer(signInWait)
	defer t.Stop()
	select {
	case e.signingIn <- struct{}{}:
		return func() { <-e.signingIn }, true
	case <-t.C:
	case <-ctx.Done():
	}
	return nil, false
}

func (h configService) EnterpriseSignOut(ctx context.Context, _ req[pb.EnterpriseSignOutRequest]) (*connect.Response[pb.EnterpriseSignOutResponse], error) {
	c, err := h.s.enterpriseClient()
	if err != nil {
		return nil, invalid(err)
	}
	if c != nil {
		if err := c.SignOut(ctx); err != nil {
			// Signed out here all the same.
			slog.Warn("signing out of the organization's service", "error", err)
		}
		h.changed(ctx, "", "")
	}
	return ok(&pb.EnterpriseSignOutResponse{State: h.s.enterpriseState(ctx, c, false)})
}

// brandingDir is the organization's folder (spec_053_enterprise EN-54):
// ~/.blitz/enterprise/<the service's host>, so another's never mixes in.
func (s *Server) brandingDir(c *enterprise.Client) string {
	return config.EnterpriseDir(s.configDir, c.URL())
}

func brandingMsg(b *enterprise.Branding) *pb.Branding {
	if b == nil {
		return nil
	}
	out := &pb.Branding{Name: b.Name, ShortName: b.ShortName, Accent: b.Accent, AccentDark: b.AccentDark, Support: b.Support, About: b.About, Images: b.Images}
	for _, d := range b.Terms {
		out.Documents = append(out.Documents, &pb.OrgDocument{Document: d.Document, Version: d.Version, Text: d.Text, Url: d.URL})
	}
	return out
}

func (h configService) GetBranding(ctx context.Context, r req[pb.GetBrandingRequest]) (*connect.Response[pb.GetBrandingResponse], error) {
	c, err := h.s.enterpriseClient()
	if err != nil {
		return nil, invalid(err)
	}
	if c == nil {
		return ok(&pb.GetBrandingResponse{})
	}
	dir := h.s.brandingDir(c)
	if !r.Msg.Refresh {
		return ok(&pb.GetBrandingResponse{Branding: brandingMsg(enterprise.LoadBranding(dir))})
	}
	cctx, cancel := context.WithTimeout(ctx, discoverTimeout)
	defer cancel()
	b, err := c.RefreshBranding(cctx, dir)
	if b != nil {
		// The service's own words (notifications) say the organization's name too (EN-51).
		i18n.SetAppName(b.Name)
	}
	res := &pb.GetBrandingResponse{Branding: brandingMsg(b)}
	if err != nil {
		res.Error = err.Error()
	}
	return ok(res)
}

func (h configService) GetTerms(ctx context.Context, _ req[pb.GetTermsRequest]) (*connect.Response[pb.GetTermsResponse], error) {
	c, err := h.s.enterpriseClient()
	if err != nil {
		return nil, invalid(err)
	}
	if c == nil {
		return nil, apiError(connect.CodeFailedPrecondition, "NOT_CONNECTED", errors.New("connect to your organization's service first"))
	}
	t, err := c.Terms(ctx)
	if err != nil {
		return nil, enterpriseError(err)
	}
	return ok(&pb.GetTermsResponse{Version: t.Version, Accepted: t.Accepted, Text: t.Text, Url: t.URL})
}

func (h configService) AcceptTerms(ctx context.Context, r req[pb.AcceptTermsRequest]) (*connect.Response[pb.AcceptTermsResponse], error) {
	c, err := h.s.enterpriseClient()
	if err != nil {
		return nil, invalid(err)
	}
	if c == nil {
		return nil, apiError(connect.CodeFailedPrecondition, "NOT_CONNECTED", errors.New("connect to your organization's service first"))
	}
	if err := c.AcceptTerms(ctx, r.Msg.Version); err != nil {
		return nil, enterpriseError(err)
	}
	h.changed(ctx, "", "") // models refused for the terms can be built now
	return ok(&pb.AcceptTermsResponse{State: h.s.enterpriseState(ctx, c, false)})
}

// enterpriseError gives an error from the organization's service its
// code: signed out, a refusal by its status, else unavailable.
func enterpriseError(err error) error {
	var ref *enterprise.Refusal
	switch {
	case errors.Is(err, enterprise.ErrNotSignedIn):
		return apiError(connect.CodeUnauthenticated, "NOT_SIGNED_IN", err)
	case errors.As(err, &ref) && ref.Status == http.StatusConflict:
		return apiError(connect.CodeAborted, "CONFLICT", err)
	case errors.As(err, &ref) && ref.Status/100 == 4:
		// The service's own code, upper-cased (spec_021 SVC-30a).
		return apiError(connect.CodeFailedPrecondition, cmp.Or(strings.ToUpper(ref.Code), "REFUSED"), err)
	default:
		return apiError(connect.CodeUnavailable, "UNREACHABLE", err)
	}
}

// policyState is the person's effective policy and the providers it lets
// them use, as the window shows them (EN-35, EN-39).
func policyState(o config.OrgLayer) ([]*pb.PolicySetting, []*pb.OwnProviderPolicy) {
	var settings []*pb.PolicySetting
	for _, path := range slices.Sorted(maps.Keys(o.Explain)) {
		d := o.Explain[path]
		v, _ := json.Marshal(d.Value)
		settings = append(settings, &pb.PolicySetting{Path: path, ValueJson: string(v), Level: d.Level, By: d.By, Locked: d.Locked})
	}
	var own []*pb.OwnProviderPolicy
	for _, p := range config.Providers {
		if ok, models := o.Policy.OwnProvider(p); ok {
			own = append(own, &pb.OwnProviderPolicy{Provider: p, Models: models})
		}
	}
	return settings, own
}
