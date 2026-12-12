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

package bridge

import (
	"fmt"
	"strings"

	acp "github.com/coder/acp-go-sdk"
)

func toACPModes(opts SessionOptions) *acp.SessionModeState {
	if len(opts.Modes) == 0 {
		return nil
	}
	modes := make([]acp.SessionMode, 0, len(opts.Modes))
	for _, m := range opts.Modes {
		sm := acp.SessionMode{
			Id:   acp.SessionModeId(m.ID),
			Name: m.Name,
		}
		if m.Description != "" {
			sm.Description = acp.Ptr(m.Description)
		}
		modes = append(modes, sm)
	}
	current := opts.CurrentMode
	if current == "" {
		current = opts.Modes[0].ID
	}
	return &acp.SessionModeState{
		AvailableModes: modes,
		CurrentModeId:  acp.SessionModeId(current),
	}
}

func toACPConfigOptions(opts SessionOptions) []acp.SessionConfigOption {
	var out []acp.SessionConfigOption

	if len(opts.Modes) > 0 {
		sel := make(acp.SessionConfigSelectOptionsUngrouped, 0, len(opts.Modes))
		for _, m := range opts.Modes {
			sel = append(sel, toSelectChoice(m.ID, m.Name, m.Description))
		}
		out = append(out, newSelectConfigOption(
			"mode", "Permission Mode",
			"Controls which actions run automatically vs prompt for approval",
			acp.SessionConfigOptionCategoryMode,
			firstNonEmpty(opts.CurrentMode, opts.Modes[0].ID),
			sel,
		))
	}

	if len(opts.Models) > 0 {
		sel := make(acp.SessionConfigSelectOptionsUngrouped, 0, len(opts.Models))
		for _, m := range opts.Models {
			sel = append(sel, toSelectChoice(m.ID, m.Name, ""))
		}
		out = append(out, newSelectConfigOption(
			"model", "Model",
			"LLM model for this session",
			acp.SessionConfigOptionCategoryModel,
			firstNonEmpty(opts.CurrentModel, opts.Models[0].ID),
			sel,
		))
	}

	if len(opts.Efforts) > 0 {
		sel := make(acp.SessionConfigSelectOptionsUngrouped, 0, len(opts.Efforts))
		for _, e := range opts.Efforts {
			sel = append(sel, toSelectChoice(e.ID, e.Name, e.Description))
		}
		out = append(out, newSelectConfigOption(
			"thought_level", "Reasoning Effort",
			"Controls model reasoning depth",
			acp.SessionConfigOptionCategoryThoughtLevel,
			firstNonEmpty(opts.CurrentEffort, "auto"),
			sel,
		))
	}

	return out
}

func toSelectChoice(id, name, desc string) acp.SessionConfigSelectOption {
	opt := acp.SessionConfigSelectOption{
		Value: acp.SessionConfigValueId(id),
		Name:  name,
	}
	if desc != "" {
		opt.Description = acp.Ptr(desc)
	}
	return opt
}

func newSelectConfigOption(
	id, name, desc string,
	cat acp.SessionConfigOptionCategory,
	current string,
	choices acp.SessionConfigSelectOptionsUngrouped,
) acp.SessionConfigOption {
	return acp.SessionConfigOption{
		Select: &acp.SessionConfigOptionSelect{
			Id:           acp.SessionConfigId(id),
			Name:         name,
			Description:  acp.Ptr(desc),
			Category:     &cat,
			CurrentValue: acp.SessionConfigValueId(current),
			Options:      acp.SessionConfigSelectOptions{Ungrouped: &choices},
			Type:         "select",
		},
	}
}

func toPromptInput(blocks []acp.ContentBlock) PromptInput {
	out := make([]PromptBlock, 0, len(blocks))
	for _, b := range blocks {
		switch {
		case b.Text != nil:
			out = append(out, PromptBlock{
				Kind: BlockText,
				Text: b.Text.Text,
			})
		case b.Image != nil:
			out = append(out, PromptBlock{
				Kind:     BlockImage,
				Data:     b.Image.Data,
				MIMEType: b.Image.MimeType,
				URI:      derefString(b.Image.Uri),
			})
		case b.Resource != nil:
			if blk, ok := promptBlockFromResource(b.Resource.Resource); ok {
				out = append(out, blk)
			}
		case b.ResourceLink != nil:
			out = append(out, PromptBlock{
				Kind:        BlockResourceLink,
				URI:         b.ResourceLink.Uri,
				Name:        b.ResourceLink.Name,
				Title:       derefString(b.ResourceLink.Title),
				Description: derefString(b.ResourceLink.Description),
				MIMEType:    derefString(b.ResourceLink.MimeType),
			})
		}
	}
	return PromptInput{Blocks: out}
}

func promptBlockFromResource(res acp.EmbeddedResourceResource) (PromptBlock, bool) {
	if tr := res.TextResourceContents; tr != nil {
		return PromptBlock{
			Kind:     BlockResource,
			URI:      tr.Uri,
			MIMEType: derefString(tr.MimeType),
			Text:     tr.Text,
		}, true
	}
	if br := res.BlobResourceContents; br != nil {
		mimeType := derefString(br.MimeType)
		if strings.HasPrefix(mimeType, "image/") {
			return PromptBlock{
				Kind:     BlockImage,
				Data:     br.Blob,
				MIMEType: mimeType,
				URI:      br.Uri,
			}, true
		}
	}
	return PromptBlock{}, false
}

func toACPStopReason(reason StopReason) acp.StopReason {
	switch reason {
	case StopReasonMaxTokens:
		return acp.StopReasonMaxTokens
	case StopReasonMaxTurnRequests:
		return acp.StopReasonMaxTurnRequests
	case StopReasonRefusal:
		return acp.StopReasonRefusal
	case StopReasonCancelled:
		return acp.StopReasonCancelled
	default:
		return acp.StopReasonEndTurn
	}
}

func toACPUsage(u TurnUsage) *acp.Usage {
	out := &acp.Usage{
		InputTokens:  u.InputTokens,
		OutputTokens: u.OutputTokens,
		TotalTokens:  u.TotalTokens,
	}
	if u.CachedReadTokens > 0 {
		out.CachedReadTokens = acp.Ptr(u.CachedReadTokens)
	}
	if u.CachedWriteTokens > 0 {
		out.CachedWriteTokens = acp.Ptr(u.CachedWriteTokens)
	}
	if u.ThoughtTokens > 0 {
		out.ThoughtTokens = acp.Ptr(u.ThoughtTokens)
	}
	return out
}

func toACPPlanStatus(status string) acp.PlanEntryStatus {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "done", "completed":
		return acp.PlanEntryStatusCompleted
	case "in_progress":
		return acp.PlanEntryStatusInProgress
	default:
		return acp.PlanEntryStatusPending
	}
}

func buildPermissionRequest(sessionID acp.SessionId, cwd string, ev ApprovalEvent) acp.RequestPermissionRequest {
	return acp.RequestPermissionRequest{
		SessionId: sessionID,
		ToolCall:  buildPermissionToolCall(cwd, ev),
		Options:   buildPermissionOptions(ev),
	}
}

func buildPermissionOptions(ev ApprovalEvent) []acp.PermissionOption {
	options := []acp.PermissionOption{
		{
			OptionId: acp.PermissionOptionId("allow_once"),
			Name:     "Allow once",
			Kind:     acp.PermissionOptionKindAllowOnce,
		},
	}
	if ev.Key != "" {
		sessionLabel := "Allow for session"
		alwaysLabel := "Always allow"
		if ev.ScopeLabel != "" {
			sessionLabel = fmt.Sprintf("Allow for session (%s)", ev.ScopeLabel)
			alwaysLabel = fmt.Sprintf("Always allow (%s)", ev.ScopeLabel)
		}
		options = append(options,
			acp.PermissionOption{
				OptionId: acp.PermissionOptionId("allow_session"),
				Name:     sessionLabel,
				Kind:     acp.PermissionOptionKindAllowAlways,
			},
			acp.PermissionOption{
				OptionId: acp.PermissionOptionId("allow_always"),
				Name:     alwaysLabel,
				Kind:     acp.PermissionOptionKindAllowAlways,
			},
		)
	}
	return append(options, acp.PermissionOption{
		OptionId: acp.PermissionOptionId("reject_once"),
		Name:     "Deny",
		Kind:     acp.PermissionOptionKindRejectOnce,
	})
}

func buildElicitationRequest(sessionID acp.SessionId, ev QuestionEvent) acp.CreateElicitationRequest {
	prop := buildQuestionProperty(ev)
	schema := acp.ElicitationSchema{
		Type: acp.ElicitationSchemaTypeObject,
		Properties: map[string]acp.ElicitationPropertySchema{
			"answer": prop,
		},
		Required: []string{"answer"},
	}
	return acp.CreateElicitationRequest{
		Form: &acp.CreateElicitationForm{
			Mode:            "form",
			Message:         ev.Question,
			RequestedSchema: schema,
			Session:         &acp.ElicitationSessionScope{SessionId: sessionID},
		},
	}
}

func buildQuestionProperty(ev QuestionEvent) acp.ElicitationPropertySchema {
	if ev.MultiSelect && (len(ev.Choices) > 0 || len(ev.Options) > 0) {
		var items acp.MultiSelectItems
		if len(ev.Choices) > 0 {
			items.Titled = &acp.TitledMultiSelectItems{AnyOf: choicesToEnumOptions(ev.Choices)}
		} else {
			items.String = &acp.MultiSelectItemsString{
				Type: "string",
				Enum: append([]string(nil), ev.Options...),
			}
		}
		return acp.ElicitationPropertySchema{
			Array: &acp.ElicitationPropertySchemaArray{
				Type:  "array",
				Title: acp.Ptr("Answer"),
				Items: items,
			},
		}
	}

	strProp := &acp.ElicitationPropertySchemaString{
		Type:  "string",
		Title: acp.Ptr("Answer"),
	}
	if len(ev.Choices) > 0 {
		strProp.OneOf = choicesToEnumOptions(ev.Choices)
	} else if len(ev.Options) > 0 {
		strProp.Enum = append([]string(nil), ev.Options...)
	}
	return acp.ElicitationPropertySchema{String: strProp}
}

func choicesToEnumOptions(choices []QuestionChoice) []acp.EnumOption {
	opts := make([]acp.EnumOption, 0, len(choices))
	for _, ch := range choices {
		eo := acp.EnumOption{Const: ch.Label, Title: ch.Label}
		if ch.Summary != "" {
			eo.Description = acp.Ptr(ch.Summary)
		}
		opts = append(opts, eo)
	}
	return opts
}

func extractElicitationAnswer(resp acp.CreateElicitationResponse) string {
	if resp.Accept == nil || len(resp.Accept.Content) == 0 {
		return ""
	}
	val, ok := resp.Accept.Content["answer"]
	if !ok {
		for _, v := range resp.Accept.Content {
			val = v
			break
		}
	}
	switch {
	case val.String != nil:
		return string(*val.String)
	case val.StringArray != nil:
		return strings.Join([]string(*val.StringArray), "\n")
	case val.Boolean != nil:
		if *val.Boolean {
			return "true"
		}
		return "false"
	case val.Integer != nil:
		return fmt.Sprintf("%d", int64(*val.Integer))
	case val.Number != nil:
		return fmt.Sprintf("%g", float64(*val.Number))
	default:
		return ""
	}
}

func derefString(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
