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

package runtime

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The api provider's bodies (spec_015_models MDL-104, MDL-106): requests
// never stored or streamed and without what the model refuses, and the
// gateway's answers made into what the openai adapter reads. Only the
// fields named change; the rest is kept as the bytes it was.

// samplingParams are the request fields a model that rejects sampling
// refuses.
var samplingParams = []string{"temperature", "top_p"}

// droppableParams are the request fields the api provider leaves out once
// the gateway refuses them for the model (MDL-104b): tuning the request
// can do without, never what it says.
var droppableParams = []string{"temperature", "top_p", "top_k", "seed", "reasoning", "reasoning_effort", "max_output_tokens", "parallel_tool_calls", "prompt_cache_key"}

// rejectsSampling reports whether a model behind a gateway refuses
// temperature and top_p: current Claude models (as for the anthropic
// provider) and OpenAI's reasoning models, matching modelinfo.go.
func rejectsSampling(model string) bool {
	return !builtinInfo("", canonicalModel(model)).Sampling
}

// Refusal message shapes across OpenAI, Anthropic, Gemini, and corporate
// gateways.
var (
	unsupportedParamText = regexp.MustCompile(`(?i)Unsupported (?:parameter|value): '([^']+)'`)
	bothSamplingText     = regexp.MustCompile(`(?i)\b(?:temperature and top_p|top_p and temperature)\b[^.\n]*cannot both be specified`)
	backtickParamText    = regexp.MustCompile("(?i)`(temperature|top_p|top_k|seed|reasoning|reasoning_effort|max_output_tokens|parallel_tool_calls|prompt_cache_key)`\\s+is\\s+(?:deprecated|not supported)")
	paramRefusalBefore   = regexp.MustCompile(`(?i)(?:required default|only the default)\s+(temperature|top_p|top_k|seed)\b`)
	paramRefusalAfter    = regexp.MustCompile(`(?i)\b(temperature|top_p|top_k|seed|reasoning|reasoning_effort|max_output_tokens|parallel_tool_calls|prompt_cache_key)\b[^.\n]*(?:is not supported|not supported|is deprecated|cannot be set|must be|only the default|may only be set|extra inputs are not permitted)`)
	unknownNameParamText = regexp.MustCompile(`Unknown name "([A-Za-z_]+)"`)
)

func normalizeParamName(name string) string {
	switch strings.ToLower(name) {
	case "topp":
		return "top_p"
	case "topk":
		return "top_k"
	case "maxoutputtokens":
		return "max_output_tokens"
	default:
		return strings.ToLower(name)
	}
}

// unsupportedParam is the request field a 400's body says the model
// doesn't take: OpenAI's code unsupported_parameter or unsupported_value
// with its param, else the field its message names; "" when it says
// neither.
func unsupportedParam(errBody []byte) string {
	var e struct {
		Message string `json:"message"`
		Error   struct {
			Code    string `json:"code"`
			Param   string `json:"param"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(errBody, &e) != nil {
		return ""
	}
	if (e.Error.Code == "unsupported_parameter" || e.Error.Code == "unsupported_value") && e.Error.Param != "" {
		return normalizeParamName(e.Error.Param)
	}
	msg := cmp.Or(e.Error.Message, e.Message)
	if msg == "" {
		return ""
	}
	if bothSamplingText.MatchString(msg) {
		return "top_p"
	}
	for _, re := range []*regexp.Regexp{unsupportedParamText, backtickParamText, paramRefusalBefore, paramRefusalAfter, unknownNameParamText} {
		if m := re.FindStringSubmatch(msg); m != nil {
			return normalizeParamName(m[1])
		}
	}
	return ""
}

// stripBodyFields removes the fields in drop from a JSON object body without
// injecting Responses-only fields; a body that isn't a JSON object is left as
// it is.
func stripBodyFields(body []byte, drop []string) []byte {
	if len(drop) == 0 {
		return body
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(body, &m) != nil || m == nil {
		return body
	}
	changed := false
	for _, k := range drop {
		if _, ok := m[k]; ok {
			delete(m, k)
			changed = true
		}
	}
	if !changed {
		return body
	}
	out, err := json.Marshal(m)
	if err != nil {
		return body
	}
	return out
}

// hasField reports whether body is a JSON object with the field.
func hasField(body []byte, field string) bool {
	var m map[string]json.RawMessage
	_ = json.Unmarshal(body, &m)
	_, ok := m[field]
	return ok
}

// requestBodyFor is a /responses request body with "store" false,
// "stream" as stream says, and the fields in drop left out; a body that
// isn't a JSON object is left as it is.
func requestBodyFor(body []byte, drop []string, stream bool) []byte {
	var m map[string]json.RawMessage
	if json.Unmarshal(body, &m) != nil || m == nil {
		return body
	}
	m["store"], m["stream"] = json.RawMessage("false"), json.RawMessage(strconv.FormatBool(stream))
	for k := range m {
		if slices.Contains(drop, k) {
			delete(m, k)
		}
	}
	out, err := json.Marshal(m)
	if err != nil {
		return body
	}
	return out
}

// foldStream makes a streamed /responses answer (server-sent events) the
// one response the adapter reads: the response its last event carries
// (response.completed, response.incomplete or response.failed), or a
// failed one from an error event (MDL-100c). The stream is what keeps a
// long reply from being cut by a timeout between Blitz and the model; the
// adapter itself reads replies whole. An answer that isn't a stream is
// left as it is.
func foldStream(res *http.Response) error {
	if res.Body == nil || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
		return nil
	}
	defer res.Body.Close()
	var final json.RawMessage
	sc := bufio.NewScanner(res.Body)
	sc.Buffer(make([]byte, 64<<10), 64<<20)
	var data bytes.Buffer
	end := func() {
		var e struct {
			Type     string          `json:"type"`
			Response json.RawMessage `json:"response"`
			Message  string          `json:"message"`
		}
		if json.Unmarshal(data.Bytes(), &e) == nil {
			switch e.Type {
			case "response.completed", "response.incomplete", "response.failed":
				final = e.Response
			case "error":
				final, _ = json.Marshal(map[string]any{"status": "failed", "output": []any{}, "error": map[string]string{"message": e.Message}})
			}
		}
		data.Reset()
	}
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			end()
		case strings.HasPrefix(line, "data:"):
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
	}
	end()
	if err := sc.Err(); err != nil {
		return fmt.Errorf("the model's reply broke off: %w", err)
	}
	if final == nil {
		return errors.New("the model's reply ended before it was complete")
	}
	res.Body = io.NopCloser(bytes.NewReader(final))
	res.ContentLength = int64(len(final))
	res.Header.Set("Content-Type", "application/json")
	res.Header.Set("Content-Length", strconv.Itoa(len(final)))
	return nil
}

// streamRequested reports whether a /responses request body asks for a
// stream: the adapter's streaming call does, its one-shot call doesn't.
func streamRequested(body []byte) bool {
	var m struct {
		Stream bool `json:"stream"`
	}
	return json.Unmarshal(body, &m) == nil && m.Stream
}

// isEventStream reports whether res is server-sent events.
func isEventStream(res *http.Response) bool {
	return strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream")
}

// asEventStream makes a whole /responses answer the one event of a stream,
// response.completed (or response.failed), for an adapter reading a
// stream from a gateway that doesn't send one.
func asEventStream(res *http.Response) error {
	body, err := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if err != nil {
		return err
	}
	var r struct {
		Status string `json:"status"`
	}
	event := "response.completed"
	if json.Unmarshal(body, &r) == nil && r.Status == "failed" {
		event = "response.failed"
	}
	data, err := json.Marshal(map[string]json.RawMessage{"type": json.RawMessage(strconv.Quote(event)), "response": body})
	if err != nil {
		return err
	}
	out := "event: " + event + "\ndata: " + string(data) + "\n\n"
	res.Body = io.NopCloser(strings.NewReader(out))
	res.ContentLength = int64(len(out))
	res.Header.Set("Content-Type", "text/event-stream")
	res.Header.Set("Content-Length", strconv.Itoa(len(out)))
	return nil
}

// fixResponse makes a successful /responses answer what the adapter
// reads: an error message under any status is a failure, and a message's
// "text" content is "output_text". A body that isn't JSON is left alone.
func fixResponse(res *http.Response) error {
	if res.Body == nil {
		return nil
	}
	body, err := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if err != nil {
		return err
	}
	if fixed, changed := fixResponseBody(body); changed {
		body = fixed
		res.ContentLength = int64(len(body))
		res.Header.Set("Content-Length", strconv.Itoa(len(body)))
	}
	res.Body = io.NopCloser(bytes.NewReader(body))
	return nil
}

// fixResponseBody is body fixed as fixResponse says, and whether anything
// changed.
func fixResponseBody(body []byte) ([]byte, bool) {
	var m map[string]json.RawMessage
	if json.Unmarshal(body, &m) != nil || m == nil {
		return body, false
	}
	changed := false
	var e struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(m["error"], &e) == nil && e.Message != "" && string(m["status"]) != `"failed"` {
		m["status"], changed = json.RawMessage(`"failed"`), true
	}
	var output []map[string]json.RawMessage
	if json.Unmarshal(m["output"], &output) == nil {
		outputChanged := false
		for _, item := range output {
			if string(item["type"]) == `"message"` && fixTextParts(item) {
				outputChanged = true
			}
		}
		if outputChanged {
			if b, err := json.Marshal(output); err == nil {
				m["output"], changed = b, true
			}
		}
	}
	if !changed {
		return body, false
	}
	out, err := json.Marshal(m)
	if err != nil {
		return body, false
	}
	return out, true
}

// fixTextParts renames a message item's "text" content parts to
// "output_text", reporting whether it changed any.
func fixTextParts(item map[string]json.RawMessage) bool {
	var content []map[string]json.RawMessage
	if json.Unmarshal(item["content"], &content) != nil {
		return false
	}
	changed := false
	for _, part := range content {
		if string(part["type"]) == `"text"` {
			part["type"], changed = json.RawMessage(`"output_text"`), true
		}
	}
	if !changed {
		return false
	}
	b, err := json.Marshal(content)
	if err != nil {
		return false
	}
	item["content"] = b
	return true
}
