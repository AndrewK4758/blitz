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

package engine

import (
	"context"
	"errors"
	"fmt"
	"io/fs"

	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/engine/optimizer"
	"github.com/retail-cortex/blitz/pkg/engine/runtime"
	"github.com/retail-cortex/blitz/pkg/engine/session"
)

// SessionOptimizer is conversation id's prompt and context optimizer
// settings, resolved (.agents/specs/008 OPT-09).
func (w *Workspace) SessionOptimizer(_ context.Context, id string) (api.OptimizerSettings, error) {
	o, err := w.storage.Optimizer(id)
	if err != nil {
		return api.OptimizerSettings{}, sessionErr(id, err)
	}
	return optimizerAPI(o), nil
}

// SetSessionOptimizer replaces conversation id's optimizer settings from
// its next model call and returns them resolved. An unknown mode is an
// InvalidSettingError.
func (w *Workspace) SetSessionOptimizer(_ context.Context, id string, s api.OptimizerSettings) (api.OptimizerSettings, error) {
	if s.Mode != "" && !optimizer.ValidMode(s.Mode) {
		return api.OptimizerSettings{}, &api.InvalidSettingError{Err: fmt.Errorf("optimizer mode must be %s or %s, not %q", optimizer.ModeGeneral, optimizer.ModeCoding, s.Mode)}
	}
	if s.MaxToolTokens < 0 {
		return api.OptimizerSettings{}, &api.InvalidSettingError{Err: fmt.Errorf("optimizer tool budget must be positive, not %d", s.MaxToolTokens)}
	}
	filler := s.StripFiller
	o := optimizer.Settings{Enabled: s.Enabled, Mode: s.Mode, MaxToolTokens: s.MaxToolTokens, StripFiller: &filler}
	if err := w.storage.SetOptimizer(id, o); err != nil {
		return api.OptimizerSettings{}, sessionErr(id, err)
	}
	return optimizerAPI(o), nil
}

// sessionErr is err, as ErrSessionNotFound when session id doesn't exist
// or can't be a session's.
func sessionErr(id string, err error) error {
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, session.ErrInvalidID) {
		return fmt.Errorf("%w: %s", api.ErrSessionNotFound, id)
	}
	return err
}

// optimizerAPI is o resolved, as front ends see it.
func optimizerAPI(o optimizer.Settings) api.OptimizerSettings {
	r := o.Resolve()
	return api.OptimizerSettings{Enabled: r.Enabled, Mode: r.Mode, MaxToolTokens: r.MaxToolTokens, StripFiller: r.Filler()}
}

// sessionOptimizer is the run option for session id's optimizer on st,
// when it is on (OPT-01).
func sessionOptimizer(st *session.Storage, id string) []runtime.ExecOption {
	o, err := st.Optimizer(id)
	if err != nil || !o.Enabled {
		return nil
	}
	return []runtime.ExecOption{runtime.WithOptimizer(o)}
}
