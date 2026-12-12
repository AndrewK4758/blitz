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
	"context"
	"errors"
	"path/filepath"
	"strings"

	"connectrpc.com/connect"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine/skills"
	"github.com/retail-cortex/blitz/pkg/secrets"
	"github.com/retail-cortex/blitz/pkg/skillreg"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
)

// Skill registries for the desktop app's Settings › Resources › Skills (spec_013_skills
// SK-90..SK-96): the same store `blitz skills` uses, in the service's
// settings directory.

func (s *Server) skillStore() *skillreg.Store {
	if s.configDir == "" {
		return skillreg.Default()
	}
	return &skillreg.Store{
		File:       filepath.Join(s.configDir, "skill-registries.toml"),
		UserSkills: filepath.Join(s.configDir, "skills"),
		Secrets:    secrets.Default(s.configDir),
	}
}

// skillError maps the registries' errors to Connect codes and reasons.
func skillError(err error) error {
	switch {
	case errors.Is(err, skillreg.ErrNoRegistry):
		return apiError(connect.CodeNotFound, "NO_REGISTRY", err)
	case errors.Is(err, skillreg.ErrNotOffered):
		return apiError(connect.CodeNotFound, "NOT_OFFERED", err)
	case errors.Is(err, skillreg.ErrAmbiguous):
		return apiError(connect.CodeInvalidArgument, "AMBIGUOUS", err)
	case errors.Is(err, skillreg.ErrHash):
		return apiError(connect.CodeFailedPrecondition, "HASH_MISMATCH", err)
	case errors.Is(err, skillreg.ErrExists):
		return apiError(connect.CodeAlreadyExists, "SKILL_EXISTS", err)
	case errors.Is(err, skillreg.ErrNotInstalled):
		return apiError(connect.CodeNotFound, "NOT_INSTALLED", err)
	}
	// An index or archive that couldn't be read: the registry's trouble,
	// never the service's (not Unavailable, which means the service went).
	return apiError(connect.CodeFailedPrecondition, "REGISTRY_FAILED", err)
}

func (h configService) installedSkill(i skillreg.Installed) *pb.InstalledSkill {
	out := &pb.InstalledSkill{Name: i.Name, Registry: i.Registry, Version: i.Version, Dir: i.Dir, Installed: timestamp(i.Time)}
	out.Review, _ = h.skillReview(i.Dir) // a registry's skill with scripts is reviewed before they run unasked
	return out
}

// skillTrust is the store of reviewed skills in the service's settings
// directory (spec_013_skills SK-108).
func (h configService) skillTrust() *config.HashTrust {
	return config.OpenSkillTrust(config.ConfigDir(h.s.configDir))
}

// loadSkillForDir loads dir under external root confinement whenever any open
// workspace owns dir as an attached external directory (failing closed for
// files-only external directories and confined rejections instead of falling
// back to unconfined LoadFolder).
func (h configService) loadSkillForDir(dir, expectedHash string) (*skills.Skill, error) {
	if h.s != nil {
		var firstSkill *skills.Skill
		var firstErr error
		matchedAny := false
		for _, w := range h.s.openWorkspacesForScope("") {
			s, matched, err := w.LoadExternalSkillFolder(dir)
			if !matched {
				continue
			}
			matchedAny = true
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			if firstSkill == nil {
				firstSkill = s
			}
			if expectedHash == "" {
				return s, nil
			}
			if hash, herr := s.ContentHash(); herr == nil && hash == expectedHash {
				return s, nil
			}
		}
		if matchedAny {
			if firstSkill != nil {
				return firstSkill, nil
			}
			return nil, firstErr
		}
	}
	return skills.LoadFolder(dir)
}

// skillReview is what the scripts of the skill in folder dir are, when
// they need review (it has scripts not trusted with its content now);
// nil when they don't.
func (h configService) skillReview(dir string) (*pb.SkillReview, error) {
	s, err := h.loadSkillForDir(dir, "")
	if err != nil {
		return nil, err
	}
	if len(s.Scripts) == 0 {
		return nil, nil
	}
	hash, err := s.ContentHash()
	if err != nil {
		return nil, err
	}
	if h.skillTrust().Reviewed(dir, hash) {
		return nil, nil
	}
	out := &pb.SkillReview{Dir: dir, Hash: hash}
	for _, sc := range s.Scripts {
		if sc.RelativePath != "" && s.IsBlockedScript(sc.RelativePath) {
			continue
		}
		src := sc.RelativePath
		if src == "" {
			src = "inline"
		}
		out.Scripts = append(out.Scripts, &pb.ReviewScript{Name: sc.Name, Language: string(sc.Language), Source: src, Deps: sc.Dependencies})
	}
	if len(out.Scripts) == 0 {
		return nil, nil
	}
	return out, nil
}

func (h configService) TrustSkillScripts(_ context.Context, r req[pb.TrustSkillScriptsRequest]) (*connect.Response[pb.TrustSkillScriptsResponse], error) {
	s, err := h.loadSkillForDir(r.Msg.Dir, r.Msg.Hash)
	if err != nil {
		return nil, apiError(connect.CodeNotFound, "SKILL_NOT_FOUND", err, "dir", r.Msg.Dir)
	}
	hash, err := s.ContentHash()
	if err != nil {
		return nil, err
	}
	if hash != r.Msg.Hash {
		return nil, apiError(connect.CodeFailedPrecondition, "HASH_MISMATCH", errors.New("the skill changed since it was shown"))
	}
	if err := h.skillTrust().Trust(r.Msg.Dir, hash); err != nil {
		return nil, err
	}
	if h.s != nil {
		for _, w := range h.s.openWorkspacesForScope("") {
			w.RefreshSkillPolicy()
		}
	}
	return ok(&pb.TrustSkillScriptsResponse{})
}

func (h configService) GetSkillReview(_ context.Context, r req[pb.GetSkillReviewRequest]) (*connect.Response[pb.GetSkillReviewResponse], error) {
	review, err := h.skillReview(r.Msg.Dir)
	if err != nil {
		return nil, apiError(connect.CodeNotFound, "SKILL_NOT_FOUND", err, "dir", r.Msg.Dir)
	}
	return ok(&pb.GetSkillReviewResponse{Review: review})
}

// problems are a joined error's parts, one line each.
func problems(err error) []string {
	if err == nil {
		return nil
	}
	return strings.Split(err.Error(), "\n")
}

func (h configService) ListSkillRegistries(context.Context, req[pb.ListSkillRegistriesRequest]) (*connect.Response[pb.ListSkillRegistriesResponse], error) {
	store := h.s.skillStore()
	regs, err := store.Registries()
	if err != nil {
		return nil, skillError(err)
	}
	all, err := store.Installed()
	if err != nil {
		return nil, skillError(err)
	}
	out := &pb.ListSkillRegistriesResponse{}
	for _, r := range regs {
		out.Registries = append(out.Registries, &pb.SkillRegistry{Name: r.Name, Url: r.URL, HasToken: store.HasToken(r.Name)})
	}
	for _, i := range all {
		out.Installed = append(out.Installed, h.installedSkill(i))
	}
	return ok(out)
}

func (h configService) AddSkillRegistry(ctx context.Context, r req[pb.AddSkillRegistryRequest]) (*connect.Response[pb.AddSkillRegistryResponse], error) {
	if strings.TrimSpace(r.Msg.Url) == "" {
		return nil, invalid(errors.New("url is required"))
	}
	store := h.s.skillStore()
	idx, err := store.Add(ctx, r.Msg.Name, strings.TrimSpace(r.Msg.Url), r.Msg.Token)
	if err != nil {
		return nil, skillError(err)
	}
	regs, _ := store.Registries()
	out := &pb.AddSkillRegistryResponse{Skills: int32(len(idx.Skills))}
	for _, reg := range regs {
		if reg.URL == strings.TrimSpace(r.Msg.Url) {
			out.Registry = &pb.SkillRegistry{Name: reg.Name, Url: reg.URL, HasToken: r.Msg.Token != ""}
		}
	}
	return ok(out)
}

func (h configService) RemoveSkillRegistry(_ context.Context, r req[pb.RemoveSkillRegistryRequest]) (*connect.Response[pb.RemoveSkillRegistryResponse], error) {
	if err := h.s.skillStore().Remove(r.Msg.Name); err != nil {
		return nil, skillError(err)
	}
	return ok(&pb.RemoveSkillRegistryResponse{})
}

func (h configService) SearchRegistrySkills(ctx context.Context, r req[pb.SearchRegistrySkillsRequest]) (*connect.Response[pb.SearchRegistrySkillsResponse], error) {
	found, err := h.s.skillStore().Search(ctx, r.Msg.Query)
	out := &pb.SearchRegistrySkillsResponse{Problems: problems(err)}
	for _, f := range found {
		out.Skills = append(out.Skills, &pb.RegistrySkill{Registry: f.Registry, Name: f.Name, Description: f.Description, Version: f.Version})
	}
	return ok(out)
}

func (h configService) InstallRegistrySkill(ctx context.Context, r req[pb.InstallRegistrySkillRequest]) (*connect.Response[pb.InstallRegistrySkillResponse], error) {
	dir, err := h.scopeDir(r.Msg.Workspace)
	if err != nil {
		return nil, err
	}
	i, err := h.s.skillStore().Install(ctx, r.Msg.Ref, dir)
	if err != nil {
		return nil, skillError(err)
	}
	return ok(&pb.InstallRegistrySkillResponse{Skill: h.installedSkill(i)})
}

func (h configService) UpdateRegistrySkills(ctx context.Context, r req[pb.UpdateRegistrySkillsRequest]) (*connect.Response[pb.UpdateRegistrySkillsResponse], error) {
	done, err := h.s.skillStore().Update(ctx, r.Msg.Names...)
	out := &pb.UpdateRegistrySkillsResponse{Problems: problems(err)}
	for _, i := range done {
		out.Updated = append(out.Updated, h.installedSkill(i))
	}
	return ok(out)
}

func (h configService) UninstallRegistrySkill(_ context.Context, r req[pb.UninstallRegistrySkillRequest]) (*connect.Response[pb.UninstallRegistrySkillResponse], error) {
	dir, err := h.scopeDir(r.Msg.Workspace)
	if err != nil {
		return nil, err
	}
	i, err := h.s.skillStore().Uninstall(r.Msg.Name, dir)
	if err != nil {
		return nil, skillError(err)
	}
	return ok(&pb.UninstallRegistrySkillResponse{Skill: h.installedSkill(i)})
}

// scopeDir is a request's workspace, checked: "" for the user, else an
// absolute directory.
func (h configService) scopeDir(workspace string) (string, error) {
	if workspace == "" {
		return "", nil
	}
	if !filepath.IsAbs(workspace) {
		return "", apiError(connect.CodeInvalidArgument, "INVALID_WORKSPACE", errors.New("workspace must be an absolute directory"))
	}
	return filepath.Clean(config.ExpandHome(workspace)), nil
}

func (h configService) ListBuiltinSkills(context.Context, req[pb.ListBuiltinSkillsRequest]) (*connect.Response[pb.ListBuiltinSkillsResponse], error) {
	list, err := skills.Builtins()
	if err != nil {
		return nil, err
	}
	out := &pb.ListBuiltinSkillsResponse{}
	for _, s := range list {
		out.Skills = append(out.Skills, &pb.BuiltinSkill{Name: s.Name, Description: s.Description, Version: s.Version})
	}
	return ok(out)
}
