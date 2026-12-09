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

package config

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// UIConfig controls terminal presentation.
type UIConfig struct {
	// Style is the output style sessions start with: default, concise,
	// explanatory, or one in ~/.blitz/styles.
	Style string `toml:"style"`
	// Personality is how the root agent sounds (spec_064_personality
	// PER-20): default, a built-in (friendly, direct, mentor, cheerful,
	// calm, reviewer), or one in ~/.blitz/personalities.
	Personality string `toml:"personality"`
	Markdown    bool   `toml:"markdown"` // render model output as Markdown (TTY only)
	Spinner     bool   `toml:"spinner"`  // show progress while waiting (TTY only)
	// TerminalTitle shows the session's name in the terminal window title (TTY only).
	TerminalTitle bool   `toml:"terminal_title"`
	HistoryFile   string `toml:"history_file"` // REPL input history
	// HistorySize is how many REPL inputs the history keeps.
	HistorySize int    `toml:"history_size"`
	DiffLines   int    `toml:"diff_lines"`  // max diff lines shown in approval prompts
	Theme       string `toml:"theme"`       // glamour style: auto, dark, light, notty
	Locale      string `toml:"locale"`      // interface language, e.g. en-US, es, fr-CA
	LocalesDir  string `toml:"locales_dir"` // extra translation catalogs (*.json)
	// NotifyAfter makes a turn that runs longer than this many seconds tell
	// you when it ends, or when an approval or question waits (0: never).
	NotifyAfter int `toml:"notify_after"`
	// Notify is how the terminal tells you: both (bell and desktop
	// notification), bell, desktop or off.
	Notify string `toml:"notify"`
	// TaskAlerts is how a workflow's human task reaches you when no app
	// window is open: "notify" (a notification that opens the task's small
	// window), "open" (the window opens at once) or "off".
	TaskAlerts string `toml:"task_alerts"`
	// StatusLine is the line shown above each prompt: "default" (model,
	// mode, context, cost), a shell command that reads the session's state
	// as JSON and prints the line, or "" for none.
	StatusLine string `toml:"status_line"`
	// Editor is how the prompt edits: emacs (the default) or vim.
	Editor string `toml:"editor"`
	// Banner is what the interactive CLI shows when it starts: "full" (the
	// Blitz wordmark, then the workspace, agent, model and mode), "compact"
	// (one line, then the same) or "off" (spec_067_cli_parity CLP-02).
	Banner string `toml:"banner"`
	// Keybindings is the file that rebinds the REPL's keys.
	Keybindings string `toml:"keybindings"`
}

// ImagesConfig controls pictures sent to the model: @file.png mentions,
// /attach, /paste, --image and the view_image tool; and the image model
// the generate_image tool draws with.
type ImagesConfig struct {
	// Enabled lets images be sent to the model.
	Enabled      bool   `toml:"enabled"`
	Dir          string `toml:"dir"`           // where prepared images are kept (owner-only)
	MaxDimension int    `toml:"max_dimension"` // longest edge sent to the model, in pixels
	MaxInputMB   int    `toml:"max_input_mb"`  // largest file accepted
	RetainDays   int    `toml:"retain_days"`   // unused images are deleted after this (0 = keep)
	// Model is generate_image's image model as "provider/model", a Gemini
	// image model ("gemini/gemini-3.1-flash-image"). Empty turns
	// generate_image off.
	Model string `toml:"model"`
	// Folder is where Pictures saves pictures in the workspace ("" for
	// pictures/; spec_058_pictures PIC-51).
	Folder string `toml:"folder"`
}

// PDFConfig shapes the PDFs the export_pdf tool writes.
type PDFConfig struct {
	// PageSize is a4, letter, or auto (the default): Letter where the
	// locale's country uses it (LC_PAPER, LANG), A4 elsewhere.
	PageSize string `toml:"page_size"`
}

// SearchConfig is workspace search: an index of the workspace's files,
// the text of its PDFs and notebooks, its chats and its notes, kept in
// ~/.blitz/workspaces and brought up to date as they change.
type SearchConfig struct {
	// Enabled keeps the index (on by default). Off, search finds nothing.
	Enabled bool `toml:"enabled"`
	// Sources are what a search looks in when it names none: files,
	// documents (PDFs and notebooks), chats and notes. The default is
	// files and documents.
	Sources []string `toml:"sources"`
	// EmbeddingModel turns on semantic search: "provider/model", a Gemini
	// ("gemini/text-embedding-004"), OpenAI ("openai/text-embedding-3-small")
	// or Ollama ("ollama/nomic-embed-text") embedding model. Every indexed
	// chunk is sent to that provider, once, and each query; empty (the
	// default) keeps search local. A project's settings can't set it.
	EmbeddingModel string `toml:"embedding_model"`
	// Enrich has a model write a summary and tags for each file and
	// document, in the background after indexing, so search finds files by
	// what they're about. Off by default: each file it describes is sent
	// to that model, once per change. A project's settings can't set it.
	Enrich bool `toml:"enrich"`
	// EnrichModel is the model that describes files ("provider/model");
	// empty uses suggestions.model, else the auto mode's model, else the
	// default model.
	EnrichModel string `toml:"enrich_model"`
	// EnrichDailyLimit is how many files may be described a day, per
	// workspace (default 200).
	EnrichDailyLimit int `toml:"enrich_daily_limit"`
	// IncludeIgnored indexes the text files git ignores too (data files,
	// local notes), still skipping dependency, build and cache folders
	// (node_modules, vendor, build, dist, target, virtual environments).
	// They're hidden: shown only when hidden files are.
	IncludeIgnored bool `toml:"include_ignored"`
	// Graph builds a local workspace knowledge graph alongside search
	// (on by default when search.enabled = true), with zero LLM calls
	// unless search.enrich = true.
	Graph bool `toml:"graph"`
	// GraphMaxNodes caps the number of nodes in the workspace knowledge
	// graph (default 50000).
	GraphMaxNodes int `toml:"graph_max_nodes"`
}

// AudioConfig is spoken audio: the generate_audio tool reads text aloud
// with a speech model and writes a sound file.
type AudioConfig struct {
	// Model is the speech model as "provider/model": a Gemini text-to-speech
	// model ("gemini/gemini-2.5-flash-preview-tts") or an OpenAI one
	// ("openai/gpt-4o-mini-tts"). Empty turns generate_audio off.
	Model string `toml:"model"`
	// Voice is the voice for a single speaker, by the provider's name for
	// it ("Kore" for Gemini, "coral" for OpenAI); empty is the provider's
	// default.
	Voice string `toml:"voice"`
	// Speakers are two named voices for a conversation, such as a
	// two-host overview, whose lines start "Name: " (Gemini only).
	Speakers []SpeakerConfig `toml:"speakers"`
	// MaxChars caps the text spoken in one call (DefaultAudioMaxChars,
	// about ten minutes; Gemini's audio is uncompressed, about 3 MB a
	// minute).
	MaxChars int `toml:"max_chars"`
}

// VoiceConfig is talking to Blitz in the desktop app (spec_063_voice
// VOX-04): a live conversation with a Gemini Live model. It's the
// person's alone: a workspace's settings can't change it.
type VoiceConfig struct {
	// Enabled turns voice on; off (the default), nothing of it shows or
	// runs (VOX-02).
	Enabled bool `toml:"enabled"`
	// Model is the Gemini Live model as "gemini/<model>"; empty is the
	// newest the provider lists (VOX-06).
	Model string `toml:"model"`
	// Voice is one of Gemini's prebuilt voices (GeminiVoices); empty is
	// the personality's, else DefaultVoice.
	Voice string `toml:"voice"`
	// Listen is "tap" (Gemini hears when you start and stop) or "hold"
	// (only while the button is held).
	Listen string `toml:"listen"`
	// Summaries is when finished work is said aloud: "voice" (in a voice
	// conversation), "always" or "off".
	Summaries string `toml:"summaries"`
	// IdleMinutes ends a quiet conversation (1 to 60; 0 is the default).
	IdleMinutes int `toml:"idle_minutes"`
	// Noise is the room: "normal" (the default) or "noisy", where Gemini
	// wants clearer speech before it takes a sound for you starting to talk,
	// so background chatter doesn't interrupt it (VOX-08).
	Noise string `toml:"noise"`
	// PauseMs is how long a silence ends your turn, 200 to 5000 ms (0:
	// Gemini's own), so a pause to think doesn't get an answer too soon.
	PauseMs int `toml:"pause_ms"`
	// StartMs is how much speech it takes to count as you starting to
	// talk, 20 to 2000 ms (0: Gemini's own).
	StartMs int `toml:"start_ms"`
	// BufferMs is how much of a reply the app holds before it plays,
	// smoothing choppy audio on an uneven connection, 20 to 2000 ms (0:
	// the default, 20).
	BufferMs int `toml:"buffer_ms"`
	// Engine is how the voice hears and speaks (VOX-70): "live", a Gemini
	// Live model in its own voice; "cloud", Google Cloud's
	// Speech-to-Text, a text model and Text-to-Speech's Chirp 3: HD
	// voices, which speak in a personality's locale, at its speed and
	// pitch; or "auto" (the default), cloud when the personality tunes
	// its voice and Google Cloud is set up, else live (VOX-70a).
	Engine string `toml:"engine"`
	// TextModel is the cloud engine's model, which reads what was heard
	// and writes what's said, as "provider/model"; empty is the
	// workspace's small model ([suggestions] model).
	TextModel string `toml:"text_model"`
	// Language is the language the person speaks, for the cloud engine's
	// Speech-to-Text (a VoiceLocales tag); empty is the personality's
	// locale, else DefaultVoiceLanguage.
	Language string `toml:"language"`
	// HearModel and HearLocation are Speech-to-Text's model and where it
	// runs; empty: DefaultVoiceHearModel, in DefaultVoiceHearLocation.
	HearModel    string `toml:"hear_model"`
	HearLocation string `toml:"hear_location"`
}

// The voice's defaults and choices.
const (
	DefaultVoice       = "Kore"
	DefaultVoiceIdle   = 5
	MaxVoiceIdle       = 60
	VoiceListenTap     = "tap"
	VoiceListenHold    = "hold"
	VoiceSummaryVoice  = "voice"
	VoiceSummaryAlways = "always"
	VoiceSummaryOff    = "off"
	VoiceNoiseNormal   = "normal"
	VoiceNoiseNoisy    = "noisy"
	VoiceEngineAuto    = "auto"
	VoiceEngineLive    = "live"
	VoiceEngineCloud   = "cloud"
	// The cloud engine's defaults (VOX-70).
	DefaultVoiceLanguage     = "en-US"
	DefaultVoiceHearModel    = "long"
	DefaultVoiceHearLocation = "global"
	// A personality's speed (1: the voice's own) and pitch (semitones,
	// 0: the voice's own), and how far Text-to-Speech's speaking rate
	// goes, which both are made with (VOX-72).
	MinVoiceSpeed, MaxVoiceSpeed     = 0.5, 2.0
	MinVoicePitch, MaxVoicePitch     = -6.0, 6.0
	MinSpeakingRate, MaxSpeakingRate = 0.25, 2.0
	// The ranges of pause_ms, start_ms and buffer_ms (VOX-08).
	MinVoicePauseMs, MaxVoicePauseMs   = 200, 5000
	MinVoiceStartMs, MaxVoiceStartMs   = 20, 2000
	MinVoiceBufferMs, MaxVoiceBufferMs = 20, 2000
)

// VoiceListens and VoiceSummaries are [voice] listen's and summaries'
// values.
var (
	VoiceListens   = []string{VoiceListenTap, VoiceListenHold}
	VoiceSummaries = []string{VoiceSummaryVoice, VoiceSummaryAlways, VoiceSummaryOff}
	VoiceNoises    = []string{VoiceNoiseNormal, VoiceNoiseNoisy}
	VoiceEngines   = []string{VoiceEngineAuto, VoiceEngineLive, VoiceEngineCloud}
)

// VoiceLocales are the locales Text-to-Speech's Chirp 3: HD voices speak
// (BCP-47, as its voice names take them), which a personality may name
// (VOX-71).
var VoiceLocales = []string{
	"ar-XA", "bg-BG", "bn-IN", "cmn-CN", "cs-CZ", "da-DK", "de-DE", "el-GR", "en-AU", "en-GB", "en-IN", "en-US",
	"es-ES", "es-US", "et-EE", "fi-FI", "fr-CA", "fr-FR", "gu-IN", "he-IL", "hi-IN", "hr-HR", "hu-HU", "id-ID",
	"it-IT", "ja-JP", "kn-IN", "ko-KR", "lt-LT", "lv-LV", "ml-IN", "mr-IN", "nb-NO", "nl-BE", "nl-NL", "pa-IN",
	"pl-PL", "pt-BR", "ro-RO", "ru-RU", "sk-SK", "sl-SI", "sr-RS", "sv-SE", "sw-KE", "ta-IN", "te-IN", "th-TH",
	"tr-TR", "uk-UA", "ur-IN", "vi-VN", "yue-HK",
}

// VoiceTuning is how a personality's voice is tuned: its locale ("": the
// engine's own), its speed (1: the voice's own) and its pitch in
// semitones (0: the voice's own).
type VoiceTuning struct {
	Locale string
	Speed  float64
	Pitch  float64
}

// PitchFactor is the pitch as a ratio of frequencies: 2^(semitones/12).
func (t VoiceTuning) PitchFactor() float64 { return math.Pow(2, t.Pitch/12) }

// SpeedOrOwn is the speed, 1 when it's unset.
func (t VoiceTuning) SpeedOrOwn() float64 {
	if t.Speed <= 0 {
		return 1
	}
	return t.Speed
}

// SpeakingRate is the rate Text-to-Speech is asked for (VOX-72): Chirp
// 3: HD takes a speaking rate and no pitch, so the pitch is made by
// playing the audio faster or slower (PitchFactor), and the speech is
// asked for that much slower or faster, to come out at the speed.
func (t VoiceTuning) SpeakingRate() float64 { return t.SpeedOrOwn() / t.PitchFactor() }

// Check is why the tuning can't be spoken, or nil: a locale Chirp 3: HD
// has, a speed and pitch within their ranges, and the two together
// within what Text-to-Speech's speaking rate can do.
func (t VoiceTuning) Check() error {
	switch {
	case t.Locale != "" && !slices.Contains(VoiceLocales, t.Locale):
		return fmt.Errorf("%q isn't a locale the voices speak (en-GB, fr-CA, …)", t.Locale)
	case t.Speed != 0 && (t.Speed < MinVoiceSpeed || t.Speed > MaxVoiceSpeed || math.IsNaN(t.Speed)):
		return fmt.Errorf("a voice's speed is from %g to %g (1 is its own), not %g", MinVoiceSpeed, MaxVoiceSpeed, t.Speed)
	case t.Pitch < MinVoicePitch || t.Pitch > MaxVoicePitch || math.IsNaN(t.Pitch):
		return fmt.Errorf("a voice's pitch is from %g to %g semitones (0 is its own), not %g", MinVoicePitch, MaxVoicePitch, t.Pitch)
	}
	if r := t.SpeakingRate(); r < MinSpeakingRate-1e-9 || r > MaxSpeakingRate+1e-9 {
		return fmt.Errorf("speed %g with pitch %g is beyond the voice: lower one of them", t.SpeedOrOwn(), t.Pitch)
	}
	return nil
}

// Plain reports whether the tuning changes nothing.
func (t VoiceTuning) Plain() bool {
	return t.Locale == "" && (t.Speed == 0 || t.Speed == 1) && t.Pitch == 0
}

// EngineMode is engine as set, auto when it's unset or unknown.
func (v VoiceConfig) EngineMode() string {
	if v.Engine == VoiceEngineCloud || v.Engine == VoiceEngineLive {
		return v.Engine
	}
	return VoiceEngineAuto
}

// EngineFor is the engine a voice tuned by t is spoken with (VOX-70a):
// the one set; left to auto, cloud when the tuning changes something a
// live model can't speak and Google Cloud is set up (cloudReady), else
// live.
func (v VoiceConfig) EngineFor(t VoiceTuning, cloudReady bool) string {
	switch mode := v.EngineMode(); {
	case mode != VoiceEngineAuto:
		return mode
	case !t.Plain() && cloudReady:
		return VoiceEngineCloud
	}
	return VoiceEngineLive
}

// HearIn is the language the person speaks, for the cloud engine: [voice]
// language, else the personality's locale, else DefaultVoiceLanguage.
func (v VoiceConfig) HearIn(personality string) string {
	for _, l := range []string{v.Language, personality} {
		if slices.Contains(VoiceLocales, l) {
			return l
		}
	}
	return DefaultVoiceLanguage
}

// GeminiVoices are Gemini's prebuilt voices, by the names its speech
// configuration takes.
var GeminiVoices = []string{
	"Achernar", "Achird", "Algenib", "Algieba", "Alnilam", "Aoede", "Autonoe", "Callirrhoe", "Charon", "Despina",
	"Enceladus", "Erinome", "Fenrir", "Gacrux", "Iapetus", "Kore", "Laomedeia", "Leda", "Orus", "Puck",
	"Pulcherrima", "Rasalgethi", "Sadachbia", "Sadaltager", "Schedar", "Sulafat", "Umbriel", "Vindemiatrix", "Zephyr", "Zubenelgenubi",
}

// ListenMode is listen, or tap when it's unset or unknown.
func (v VoiceConfig) ListenMode() string {
	if v.Listen == VoiceListenHold {
		return v.Listen
	}
	return VoiceListenTap
}

// SummaryMode is summaries, or voice when it's unset or unknown.
func (v VoiceConfig) SummaryMode() string {
	if slices.Contains(VoiceSummaries, v.Summaries) {
		return v.Summaries
	}
	return VoiceSummaryVoice
}

// Idle is how long a quiet conversation lasts.
func (v VoiceConfig) Idle() time.Duration {
	if v.IdleMinutes < 1 || v.IdleMinutes > MaxVoiceIdle {
		return DefaultVoiceIdle * time.Minute
	}
	return time.Duration(v.IdleMinutes) * time.Minute
}

// NoiseMode is noise as it's used: noisy, or normal for anything else.
func (v VoiceConfig) NoiseMode() string {
	if v.Noise == VoiceNoiseNoisy {
		return VoiceNoiseNoisy
	}
	return VoiceNoiseNormal
}

// inRange is n when it's within lo and hi, else 0 (the default).
func inRange(n, lo, hi int) int {
	if n < lo || n > hi {
		return 0
	}
	return n
}

// Pause is pause_ms within its range, 0 for Gemini's own.
func (v VoiceConfig) Pause() int { return inRange(v.PauseMs, MinVoicePauseMs, MaxVoicePauseMs) }

// Start is start_ms within its range, 0 for Gemini's own.
func (v VoiceConfig) Start() int { return inRange(v.StartMs, MinVoiceStartMs, MaxVoiceStartMs) }

// Buffer is buffer_ms within its range, else the default, 20.
func (v VoiceConfig) Buffer() int {
	if b := inRange(v.BufferMs, MinVoiceBufferMs, MaxVoiceBufferMs); b > 0 {
		return b
	}
	return MinVoiceBufferMs
}

// DefaultAudioMaxChars is [audio] max_chars when it isn't set.
const DefaultAudioMaxChars = 9_000

// SpeakerConfig is one voice in a conversation.
type SpeakerConfig struct {
	Name  string `toml:"name" json:"name"`   // as the text's lines name them
	Voice string `toml:"voice" json:"voice"` // the provider's voice name
}

// MemoryConfig controls project instruction files loaded into the prompt.
type MemoryConfig struct {
	// Enabled loads project instruction files (BLITZ.md, AGENTS.md) into the
	// prompt.
	Enabled  bool     `toml:"enabled"`
	Files    []string `toml:"files"`     // names searched from the workspace up to the repo root
	Global   string   `toml:"global"`    // user-wide instructions file
	MaxBytes int      `toml:"max_bytes"` // per file
	// LocalFiles are personal instruction files (not to be committed),
	// loaded after Files in each directory.
	LocalFiles []string `toml:"local_files"`
	// RuleDirs hold rule files (*.md), relative to each directory from the
	// repo root to the workspace; a rule with frontmatter "paths" applies
	// only to matching files. GlobalRules is the user's own rule directory.
	RuleDirs    []string `toml:"rule_dirs"`
	GlobalRules string   `toml:"global_rules"`
	// Auto lets the agent save notes across sessions with its remember
	// tool, loaded into its instructions (nil: on).
	Auto *bool `toml:"auto"`
	// Summaries keeps where each session left off, for later sessions to
	// pick up (nil: on; off when Auto is).
	Summaries *bool `toml:"summaries"`
}

// AutoOn reports whether the agent keeps notes (memory.auto).
func (m MemoryConfig) AutoOn() bool { return m.Auto == nil || *m.Auto }

// SummariesOn reports whether session summaries are kept
// (memory.summaries, and memory.auto).
func (m MemoryConfig) SummariesOn() bool { return m.AutoOn() && (m.Summaries == nil || *m.Summaries) }

// ContextConfig controls conversation compaction.
type ContextConfig struct {
	// Compaction summarises older history once a prompt reaches
	// TokenThreshold tokens, keeping the RetainEvents most recent events raw.
	Compaction     bool `toml:"compaction"`
	TokenThreshold int  `toml:"token_threshold"`
	RetainEvents   int  `toml:"retain_events"`
}

// DefaultTokenThreshold is token_threshold's default. Left at it, a
// conversation is compacted at its model's own point instead: its context
// window less its maximum output, less 10% (spec_056 CA-110).
const DefaultTokenThreshold = 120_000

// PriceFor finds model's price in pricing: exact, else the longest
// configured prefix ("gemini-3.8-flash-001" uses "gemini-3.8-flash").
func PriceFor(pricing map[string]ModelPrice, model string) (ModelPrice, bool) {
	if p, ok := pricing[model]; ok {
		return p, true
	}
	best, found := "", false
	for name := range pricing {
		if strings.HasPrefix(model, name) && len(name) > len(best) {
			best, found = name, true
		}
	}
	return pricing[best], found
}

// ModelPrice is the cost per million tokens, in USD.
type ModelPrice struct {
	// InputPerMTok is the price of a million input tokens.
	InputPerMTok float64 `toml:"input_per_mtok"`
	// OutputPerMTok is the price of a million output tokens.
	OutputPerMTok float64 `toml:"output_per_mtok"`
	// CachedInputPerMTok is the price of a million input tokens read from the
	// prompt cache.
	CachedInputPerMTok float64 `toml:"cached_input_per_mtok"`
	// CacheWritePerMTok prices tokens written to the prompt cache (Anthropic
	// bills these above the input rate); 0 means the input rate.
	CacheWritePerMTok float64 `toml:"cache_write_per_mtok"`
}

// SearchPrice is what a search provider bills for its queries.
type SearchPrice struct {
	// Per1KQueries is the price of a thousand queries.
	Per1KQueries float64 `toml:"per_1k_queries"`
}

// DefaultSearchPricing are the providers' published prices past their
// free tiers: Google's grounding bills each search query Gemini runs.
var DefaultSearchPricing = map[string]SearchPrice{
	"google": {Per1KQueries: 14},
}

// SearchPriceFor is provider's price per query: the settings', else the
// default, else 0 (not billed per query, or unknown).
func (c *Config) SearchPriceFor(provider string) float64 {
	if p, ok := c.SearchPricing[provider]; ok {
		return p.Per1KQueries / 1000
	}
	return DefaultSearchPricing[provider].Per1KQueries / 1000
}

// AuditConfig controls the append-only audit log.
type AuditConfig struct {
	// Enabled records every approval and tool action in the audit log.
	Enabled bool `toml:"enabled"`
	// Dir is where the audit log is kept (owner-only).
	Dir string `toml:"dir"`
}

// LogConfig controls the diagnostic log (<dir>/blitz-YYYY-MM-DD.jsonl).
// Secrets are masked before writing, as in the audit log.
type LogConfig struct {
	Level      string `toml:"level"`       // debug, info, warn, error, or off
	Dir        string `toml:"dir"`         // owner-only
	RetainDays int    `toml:"retain_days"` // older log files are deleted (0 = keep)
	// Levels sets a level per logger, by dotted name ("gateway",
	// "gateway.token"), over Level: a logger takes its most specific
	// name's, as log4j's do. BLITZ_LOG_LEVELS adds to it.
	Levels map[string]string `toml:"levels"`
}

// TelemetryConfig controls OpenTelemetry trace and log export over OTLP/HTTP.
// It is off by default; BLITZ_TELEMETRY=1 also turns it on. Standard
// OTEL_EXPORTER_OTLP_* variables (headers, timeouts) apply.
type TelemetryConfig struct {
	// Enabled exports traces and logs over OTLP/HTTP.
	Enabled bool `toml:"enabled"`
	// Endpoint is the collector's base URL, e.g. http://localhost:4318.
	// Empty uses OTEL_EXPORTER_OTLP_ENDPOINT, then the OTLP default.
	Endpoint string `toml:"endpoint"`
	// CaptureContent exports prompts, model replies, tool arguments and tool
	// results (secrets masked). Off, spans carry only names, timings, token
	// counts and outcomes.
	CaptureContent bool `toml:"capture_content"`
}

// UsageConfig is whether Blitz counts its install as active
// (spec_054_active_installs).
type UsageConfig struct {
	// Count sends a daily ping on a day Blitz is used, which counts the
	// install as active (a random ID, the day, the front end, the version
	// and the platform); false sends nothing. On by default (AI-30).
	Count bool `toml:"count"`
}

// EnterpriseConfig is the organization's service (spec_053_enterprise).
type EnterpriseConfig struct {
	// URL is the service's address, such as https://blitz.acme.com; empty
	// for none. Set it with Settings › Providers › Organization or blitz enterprise
	// connect.
	URL string `toml:"url"`
	// WorkspacesDir is where the organization's workspaces are cloned,
	// each in <workspaces_dir>/<organization>/<handle>; ~/Blitz when unset.
	WorkspacesDir string `toml:"workspaces_dir"`
	// Managed says the machine-wide settings set URL (EN-10): the person
	// can't change or remove it.
	Managed bool `toml:"-"`
}

// SetEnterpriseURL sets [enterprise] url in the global settings, or
// removes it when u is empty; it's never a workspace's. ErrManaged when
// the machine-wide settings set it (EN-10). u is the
// service's address as the caller checked it. It returns the file's path.
func SetEnterpriseURL(prefixDir, u string) (string, error) {
	if Managed() {
		return "", ErrManaged
	}
	return editConfigFile(scopeDir(prefixDir, ""),
		func(doc string) string {
			if u == "" {
				return removeTOMLKey(doc, "enterprise", "url")
			}
			return setTOMLKey(doc, "enterprise", "url", strconv.Quote(u))
		},
		func(check map[string]any) error {
			if got := lookup(check, "enterprise", "url"); (u == "" && got != nil) || (u != "" && got != u) {
				return errors.New("could not set enterprise.url")
			}
			return nil
		})
}

// CountsUsage is the global settings' [usage] count, for what marks a
// day's use (the service, the CLI, the desktop app's host): false when
// the settings can't be read.
func CountsUsage() bool {
	cfg, err := Load("")
	return err == nil && cfg.Usage.Count
}

// NetworkCAFile is the global settings' [network] ca_file, its ~
// expanded: "" for none, or when the settings can't be read.
func NetworkCAFile() string {
	cfg, err := Load("")
	if err != nil || cfg.Network.CAFile == "" {
		return ""
	}
	return ExpandHome(cfg.Network.CAFile)
}

// CheckpointConfig controls file snapshots used by /undo and /rewind.
type CheckpointConfig struct {
	// Enabled keeps file snapshots for /undo and /rewind.
	Enabled  bool  `toml:"enabled"`
	MaxBytes int64 `toml:"max_bytes"` // total snapshot size before the oldest turns are dropped
	// Dir keeps checkpoints between runs, one directory per workspace ("":
	// in memory only).
	Dir string `toml:"dir"`
	// MaxAgeDays drops kept checkpoints older than this.
	MaxAgeDays int `toml:"max_age_days"`
}

// HookConfig runs a command at a lifecycle point. The command receives a JSON
// event on stdin. Exit code 2 blocks the action (stderr is the reason); any
// other non-zero exit is reported and ignored unless FailClosed is set.
type HookConfig struct {
	Match string `toml:"match"` // tool-name glob for tool hooks; empty matches all
	// If is a permission rule, "shell(git push *)" say: a tool hook runs
	// only for calls it matches.
	If string `toml:"if"`
	// Type is how the hook runs: "command" (the default), "http" (the event
	// is POSTed to URL) or "prompt" (a model judges it against Prompt).
	Type string `toml:"type"`
	// Command is run with bash; it gets the event as JSON on stdin.
	Command string `toml:"command"`
	// Args, instead of Command, run a program directly, without a shell.
	Args []string `toml:"args"`
	// URL is where an http hook POSTs the event.
	URL string `toml:"url"`
	// Headers go with an http hook's request; $VAR and ${VAR} are replaced
	// by the variables AllowedEnvVars names (others stay as written).
	Headers        map[string]string `toml:"headers"`
	AllowedEnvVars []string          `toml:"allowed_env_vars"`
	// Prompt is what a prompt hook asks the model to judge the event by.
	Prompt string `toml:"prompt"`
	// Model is the prompt hook's model ("provider/model"; empty: the
	// auto mode's reviewer, else the main model).
	Model string `toml:"model"`
	// TimeoutSeconds stops the hook after this long (0: 30).
	TimeoutSeconds int `toml:"timeout_seconds"`
	// FailClosed blocks the action when the hook fails, not only on exit code
	// 2.
	FailClosed bool `toml:"fail_closed"`

	// Source is the project file a hook came from ("": the user's own
	// settings).
	Source string `toml:"-" json:"-"`
}

// Hook types.
const (
	HookCommand = "command"
	HookHTTP    = "http"
	HookPrompt  = "prompt"
)

// Kind is the hook's type, "command" when unset.
func (h HookConfig) Kind() string {
	if h.Type == "" {
		return HookCommand
	}
	return h.Type
}

// Describe is what the hook runs, for people. An http hook's says the
// headers it sends and the environment variables they may carry, so
// trusting a project's hook shows what leaves the computer (PRJ-24).
func (h HookConfig) Describe() string {
	switch h.Kind() {
	case HookHTTP:
		var with []string
		if len(h.Headers) > 0 {
			with = append(with, "headers "+strings.Join(slices.Sorted(maps.Keys(h.Headers)), ", "))
		}
		if len(h.AllowedEnvVars) > 0 {
			with = append(with, "environment variables "+strings.Join(h.AllowedEnvVars, ", "))
		}
		if len(with) > 0 {
			return "POST " + h.URL + " (" + strings.Join(with, "; ") + ")"
		}
		return "POST " + h.URL
	case HookPrompt:
		return "prompt: " + h.Prompt
	}
	if len(h.Args) > 0 {
		return strings.Join(h.Args, " ")
	}
	return h.Command
}

// HooksConfig lists hooks per event.
type HooksConfig struct {
	PreTool      []HookConfig `toml:"pre_tool"`
	PostTool     []HookConfig `toml:"post_tool"`
	PromptSubmit []HookConfig `toml:"prompt_submit"`
	// Lifecycle events. session_start and prompt_submit output (plain
	// text, or additional_context) is given to the agent; stop may ask the
	// agent to continue; permission_request may answer an approval. The
	// rest only observe and run in the background.
	SessionStart      []HookConfig `toml:"session_start"`
	SessionEnd        []HookConfig `toml:"session_end"`
	Stop              []HookConfig `toml:"stop"`
	PostToolFailure   []HookConfig `toml:"post_tool_failure"`
	SubagentStart     []HookConfig `toml:"subagent_start"`
	SubagentStop      []HookConfig `toml:"subagent_stop"`
	PreCompact        []HookConfig `toml:"pre_compact"`
	PostCompact       []HookConfig `toml:"post_compact"`
	Notification      []HookConfig `toml:"notification"`
	PermissionRequest []HookConfig `toml:"permission_request"`
}

// Events gives a pointer to each event's hooks, by event name: the one
// list of events that ByEvent, Map and AppendHooks walk (a test holds it
// to HooksConfig's fields).
func (h *HooksConfig) Events() map[string]*[]HookConfig {
	return map[string]*[]HookConfig{
		"pre_tool": &h.PreTool, "post_tool": &h.PostTool, "prompt_submit": &h.PromptSubmit,
		"session_start": &h.SessionStart, "session_end": &h.SessionEnd, "stop": &h.Stop,
		"post_tool_failure": &h.PostToolFailure, "subagent_start": &h.SubagentStart, "subagent_stop": &h.SubagentStop,
		"pre_compact": &h.PreCompact, "post_compact": &h.PostCompact, "notification": &h.Notification,
		"permission_request": &h.PermissionRequest,
	}
}

// ByEvent returns the hooks for each event name.
func (h HooksConfig) ByEvent() map[string][]HookConfig {
	out := make(map[string][]HookConfig)
	for event, list := range h.Events() {
		out[event] = *list
	}
	return out
}

// Map returns h with each event's hooks replaced by fn's result for them.
func (h HooksConfig) Map(fn func([]HookConfig) []HookConfig) HooksConfig {
	for _, list := range h.Events() {
		*list = fn(*list)
	}
	return h
}

// All returns every configured hook.
func (h HooksConfig) All() []HookConfig {
	var out []HookConfig
	for _, list := range h.ByEvent() {
		out = append(out, list...)
	}
	return out
}

// MCPServerConfig describes a Model Context Protocol server. Exactly one of
// Command (stdio) or URL (streamable HTTP) is set.
type MCPServerConfig struct {
	// Name identifies the server, in mcp(server:tool) rules and /mcp.
	Name string `toml:"name"`
	// Command starts a stdio server.
	Command string `toml:"command"`
	// Args are the command's arguments.
	Args []string `toml:"args"`
	// Env are environment variables for the command.
	Env map[string]string `toml:"env"`
	// URL is a streamable HTTP server's address.
	URL string `toml:"url"`
	// Headers are sent with every request to an HTTP server.
	Headers map[string]string `toml:"headers"`
	// Disabled keeps the server configured without starting it
	// (blitz mcp disable).
	Disabled    bool     `toml:"disabled"`
	Tools       []string `toml:"tools"`        // optional allow-list of tool names
	AutoApprove bool     `toml:"auto_approve"` // skip approval for this server's tools
	Sandbox     *bool    `toml:"sandbox"`      // run stdio servers in the OS sandbox (default true)
	// Shared, for a global server (default true), runs one of it for
	// every workspace, from the home directory and with no workspace's
	// write access; false runs one in each workspace, as that workspace's
	// commands run.
	Shared *bool `toml:"shared"`
	// Prefix namespaces the server's tools: prefix "gh" exposes create_issue
	// as gh__create_issue, avoiding collisions with other servers and built-ins.
	Prefix string `toml:"prefix"`
	// Agents lists the agents offered this server's tools: empty means the
	// active primary agent only, "*" means every agent (including ones run
	// through invoke_agent).
	Agents []string `toml:"agents"`
	// TimeoutSeconds bounds one tool call (default 300). A server that fails
	// or times out twice in a row is paused, with growing back-off.
	TimeoutSeconds int `toml:"timeout_seconds"`
	// Scope is where it's configured: global (the settings every workspace
	// shares), workspace (one workspace's own, in ~/.blitz) or project (a
	// trusted .blitz/settings.toml); "" for one Blitz adds itself.
	Scope string `toml:"-"`
	// OffHere: a global server this workspace turned off (MCPConfig.Off);
	// Disabled is set too.
	OffHere bool `toml:"-"`
	// InProcess names a server Blitz runs inside its own process, in place
	// of a command or URL ("databases", spec_046_databases). Blitz sets it;
	// settings files can't.
	InProcess string `toml:"-"`
	// Fingerprint changes when an in-process server's files do, so a
	// reload restarts it.
	Fingerprint string `toml:"-"`
	// ReadOnlyTools run without asking: tools Blitz knows can't change
	// anything (a read-only database's).
	ReadOnlyTools []string `toml:"-"`
	// FileSettings are an in-process server's settings that name a file,
	// by source type (SQLite's database): a relative one is resolved
	// where its file belongs (spec_046_databases DB-17).
	FileSettings map[string][]string `toml:"-"`
	// WorkspaceOnly are an in-process server's files (of Args) whose
	// ${NAME}s it fills only from the workspace's own secrets, which Env
	// holds apart from the rest (spec_047_connectors CON-09).
	WorkspaceOnly []string `toml:"-"`
	// FileTexts are an in-process server's files (of Args) read as these
	// texts instead: an older connection file brought up to date
	// (spec_046_databases DB-21), its own left as it is.
	FileTexts map[string]string `toml:"-"`
}

// BrowserConfig controls the browser tool (spec_027_parity §5.2): a
// Chromium-family browser the agent drives, in its own profile, reaching
// what the web rules allow.
type BrowserConfig struct {
	// Enabled offers the browser tool (with web.enabled and network
	// access).
	Enabled bool `toml:"enabled"`
	// Path is the browser to run; empty finds Chrome, Chromium, Edge or
	// Brave.
	Path string `toml:"path"`
	// Visible shows the browser's window instead of running headless.
	Visible bool `toml:"visible"`
	// AllowLocal lets it reach localhost and private addresses, to test
	// the user's own app.
	AllowLocal bool `toml:"allow_local"`
	// AllowScripts runs the agent's page scripts without asking.
	AllowScripts bool `toml:"allow_scripts"`
	// Width and Height are the viewport (1280×800).
	Width  int `toml:"width"`
	Height int `toml:"height"`
	// Show is how the agent browses while the desktop app is open
	// (spec_050_agent_browser): "watch", in a tab you see; "silent", off
	// screen; or "ask" (the default), the first time in each chat.
	// Without the app, the headless browser.
	Show string `toml:"show"`
	// Open is where a page the user asks to open shows while the desktop
	// app is open (AB-10): "embedded", a web tab of the app's; "system",
	// the system's browser; or "ask" (the default), the first time in
	// each chat. Without the app, the system's browser.
	Open string `toml:"open"`
}

// BrowserShows are browser.show's values.
var BrowserShows = []string{"ask", "watch", "silent"}

// BrowserOpens are browser.open's values.
var BrowserOpens = []string{"ask", "embedded", "system"}

// LSPServerConfig is a language server: the command that runs it (over
// stdio), and the file extensions it's for.
type LSPServerConfig struct {
	// Command and its arguments, e.g. ["gopls"] or
	// ["typescript-language-server", "--stdio"].
	Command []string `toml:"command"`
	// Extensions are the files it serves, with the dot: [".go"].
	Extensions []string `toml:"extensions"`
	// Disabled turns a built-in server off.
	Disabled bool `toml:"disabled"`
}

// DefaultLSPServers are the language servers used when installed.
var DefaultLSPServers = map[string]LSPServerConfig{
	"go":         {Command: []string{"gopls"}, Extensions: []string{".go"}},
	"typescript": {Command: []string{"typescript-language-server", "--stdio"}, Extensions: []string{".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs"}},
	"python":     {Command: []string{"pyright-langserver", "--stdio"}, Extensions: []string{".py"}},
	"rust":       {Command: []string{"rust-analyzer"}, Extensions: []string{".rs"}},
}

// LSPServers are the language servers in force: the built-in ones with
// the settings' changes, then those the settings add (by language name).
func (c *Config) LSPServers() map[string]LSPServerConfig {
	out := map[string]LSPServerConfig{}
	for lang, d := range DefaultLSPServers {
		out[lang] = d
	}
	for lang, s := range c.LSP {
		d := out[lang]
		if len(s.Command) > 0 {
			d.Command = s.Command
		}
		if len(s.Extensions) > 0 {
			d.Extensions = s.Extensions
		}
		d.Disabled = s.Disabled
		if d.Disabled || len(d.Command) == 0 || len(d.Extensions) == 0 {
			delete(out, lang)
			continue
		}
		out[lang] = d
	}
	return out
}

// NetworkConfig is how Blitz reaches the network. Proxies come from the
// environment (HTTPS_PROXY, HTTP_PROXY, NO_PROXY).
type NetworkConfig struct {
	// CAFile is a PEM file of certificate authorities to trust besides the
	// system's (a company's TLS-inspecting proxy).
	CAFile string `toml:"ca_file"`
}

// PluginsConfig chooses plugins beyond those enabled in the store
// (blitz plugin enable): Enable turns installed ones on (from the user, or
// a trusted project), Disable off (the user, or any project).
type PluginsConfig struct {
	// Enable turns installed plugins on, by name.
	Enable []string `toml:"enable"`
	// Disable turns installed plugins off, by name; it wins over Enable.
	Disable []string `toml:"disable"`
	// Dirs are plugins loaded from directories for a run (--plugin-dir).
	Dirs []string `toml:"-"`
}

// PluginDir is a plugin's command directory.
type PluginDir struct {
	Dir, Plugin string
}

// MCPConfig lists MCP servers.
type MCPConfig struct {
	Servers []MCPServerConfig `toml:"servers"`
	// Off names global servers turned off in one workspace: read from the
	// workspace's own settings file only (the global file's is ignored),
	// so a workspace never changes what the others run.
	Off []string `toml:"off"`
}

// Where an MCP server is configured (MCPServerConfig.Scope).
const (
	MCPScopeGlobal    = "global"
	MCPScopeWorkspace = "workspace"
	MCPScopeProject   = "project"
)

// WebConfig controls the web_fetch tool.
type WebConfig struct {
	// Enabled offers the web_fetch tool.
	Enabled      bool     `toml:"enabled"`
	AllowDomains []string `toml:"allow_domains"` // fetched without approval (globs like *.go.dev)
	// DenyDomains are never fetched (globs).
	DenyDomains  []string `toml:"deny_domains"`
	AllowPrivate bool     `toml:"allow_private"` // permit localhost/private network targets
	// MaxBytes is the most of a page web_fetch reads.
	MaxBytes int64 `toml:"max_bytes"`
	// TimeoutSeconds stops a fetch or search that takes longer.
	TimeoutSeconds int `toml:"timeout_seconds"`
	// BrowserFallback has web_fetch load a page in the browser when a
	// plain request gets a bot check or a page that needs JavaScript (with
	// [browser] enabled; spec_008_web WEB-09).
	BrowserFallback bool `toml:"browser_fallback"`
	// SearchProvider enables web_search and /search web: "brave",
	// "tavily", "searxng" (self-hosted, needs SearchURL), or "google"
	// (Gemini's grounding with Google Search; uses the Gemini API key).
	// Empty disables it.
	SearchProvider string `toml:"search_provider"`
	SearchAPIKey   string `toml:"search_api_key"` // or BRAVE_API_KEY / TAVILY_API_KEY / GEMINI_API_KEY
	// SearchURL is a SearXNG instance's address, for search_provider
	// "searxng".
	SearchURL string `toml:"search_url"`
	// SearchModel is the Gemini model that runs "google" searches
	// (default: llm.gemini.model, else gemini-4-argon).
	SearchModel string `toml:"search_model"`
	// SearchMaxResults is how many results a web search returns (0: 5).
	SearchMaxResults int `toml:"search_max_results"`
}

// DefaultPricing holds estimated list prices for the default models, as of
// the start of PriceChanges. They change over time; override them under
// [pricing."model-name"]. Use DefaultPricingAt for the prices in effect.
var DefaultPricing = map[string]ModelPrice{
	// Gemini 3.8 Flash at its introductory price, valid through 2026-12-31
	// (PriceChanges has the price from 2027-01-01).
	"gemini-3.8-flash": {InputPerMTok: 0.75, OutputPerMTok: 3.75, CachedInputPerMTok: 0.075},
	// Gemini 4 Argon, the default model since 2026-10-13, at its price
	// through 2026-11-30 (PriceChanges has the price from 2026-12-01).
	"gemini-4-argon": {InputPerMTok: 2.00, OutputPerMTok: 10.00, CachedInputPerMTok: 0.10},
	// The rest of Gemini 4 (the owner's figures, 2026-11-26), output
	// including thinking tokens: Carbon, for deep reasoning, at Argon's
	// prices and with its change on 2026-12-01 (PriceChanges); Neon, for
	// capability at speed; Hydrogen, for speed and everyday work.
	"gemini-4-carbon":   {InputPerMTok: 2.00, OutputPerMTok: 10.00, CachedInputPerMTok: 0.10},
	"gemini-4-neon":     {InputPerMTok: 3.00, OutputPerMTok: 15.00, CachedInputPerMTok: 0.15},
	"gemini-4-hydrogen": {InputPerMTok: 1.50, OutputPerMTok: 7.50, CachedInputPerMTok: 0.075},
	"gemini-2.5-pro":    {InputPerMTok: 1.25, OutputPerMTok: 10.00, CachedInputPerMTok: 0.31},
	"gpt-4o":            {InputPerMTok: 2.50, OutputPerMTok: 10.00, CachedInputPerMTok: 1.25},
	// Claude list prices; cache reads bill at 10% of input, 5-minute cache
	// writes at 125%.
	"claude-opus-5":    {InputPerMTok: 5.00, OutputPerMTok: 25.00, CachedInputPerMTok: 0.50, CacheWritePerMTok: 6.25},
	"claude-sonnet-5":  {InputPerMTok: 2.00, OutputPerMTok: 10.00, CachedInputPerMTok: 0.20, CacheWritePerMTok: 2.50},
	"claude-haiku-4-5": {InputPerMTok: 1.00, OutputPerMTok: 5.00, CachedInputPerMTok: 0.10, CacheWritePerMTok: 1.25},
	// Gemini's speech models ([audio] model): text in, audio tokens out.
	"gemini-2.5-flash-preview-tts": {InputPerMTok: 0.50, OutputPerMTok: 10.00},
	"gemini-2.5-pro-preview-tts":   {InputPerMTok: 1.00, OutputPerMTok: 20.00},
	// Gemini's image models ([images] model): a picture is output tokens
	// (about 1,100 for a 1K picture on 3.1 Flash Image).
	"gemini-3.1-flash-image":      {InputPerMTok: 0.50, OutputPerMTok: 60.00},
	"gemini-3.1-flash-lite-image": {InputPerMTok: 0.25, OutputPerMTok: 30.00},
	"gemini-3-pro-image":          {InputPerMTok: 2.00, OutputPerMTok: 120.00},
	// Nano Banana 2.1 (the owner's figures, 2026-11-07): $30 a million
	// image tokens (1K $0.0336, 2K $0.0504, 4K $0.113); its text and
	// thinking ($7.50) are counted at the image rate, a little over.
	"gemini-nano-banana-2.1": {InputPerMTok: 1.50, OutputPerMTok: 30.00, CachedInputPerMTok: 0.15},
}

// PriceChange is a published list price that takes effect on a date.
type PriceChange struct {
	Model string
	From  time.Time // UTC
	Price ModelPrice
}

// PriceChanges are announced changes to DefaultPricing, so a build made
// before a change still prices correctly after it.
var PriceChanges = []PriceChange{
	// The introductory Gemini 3.8 Flash price ends on 2026-12-31.
	{Model: "gemini-3.8-flash", From: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
		Price: ModelPrice{InputPerMTok: 1.50, OutputPerMTok: 7.50, CachedInputPerMTok: 0.15}},
	// Gemini 4 Argon's price doubles on 2026-12-01.
	{Model: "gemini-4-argon", From: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		Price: ModelPrice{InputPerMTok: 4.00, OutputPerMTok: 20.00, CachedInputPerMTok: 0.20}},
	// So does Gemini 4 Carbon's, the same day.
	{Model: "gemini-4-carbon", From: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		Price: ModelPrice{InputPerMTok: 4.00, OutputPerMTok: 20.00, CachedInputPerMTok: 0.20}},
}

// DefaultPricingAt returns DefaultPricing with every price change in
// effect at t applied (a fresh map the caller may change).
func DefaultPricingAt(t time.Time) map[string]ModelPrice {
	out := make(map[string]ModelPrice, len(DefaultPricing))
	for k, v := range DefaultPricing {
		out[k] = v
	}
	var applied = map[string]time.Time{}
	for _, c := range PriceChanges {
		if !t.Before(c.From) && !c.From.Before(applied[c.Model]) {
			out[c.Model], applied[c.Model] = c.Price, c.From
		}
	}
	return out
}

// Dir returns the Blitz home directory (~/.blitz).
func Dir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ".blitz"
	}
	return filepath.Join(home, ".blitz")
}

func applyFeatureDefaults(c *Config) {
	dir := Dir()
	c.UI = UIConfig{
		Markdown:      true,
		Spinner:       true,
		TerminalTitle: true,
		HistoryFile:   filepath.Join(dir, "history"),
		HistorySize:   1000,
		DiffLines:     120,
		Theme:         "auto",
		Locale:        "en-US",
		LocalesDir:    filepath.Join(dir, "locales"),
		NotifyAfter:   30,
		Notify:        "both",
		TaskAlerts:    "notify",
		Editor:        "emacs",
		Banner:        "full",
		Keybindings:   filepath.Join(dir, "keybindings.toml"),
	}
	c.Memory = MemoryConfig{
		Enabled: true,
		// CLAUDE.md and GEMINI.md too, so a repository set up for another
		// agent works unchanged. BLITZ.md stays last: /memory add appends to
		// the last file.
		Files:       []string{"AGENTS.md", "CLAUDE.md", "GEMINI.md", "BLITZ.md"},
		LocalFiles:  []string{"CLAUDE.local.md", "BLITZ.local.md"},
		RuleDirs:    []string{".blitz/rules", ".agents/rules", ".claude/rules"},
		Global:      filepath.Join(dir, "BLITZ.md"),
		GlobalRules: filepath.Join(dir, "rules"),
		MaxBytes:    32 * 1024,
	}
	c.Context = ContextConfig{Compaction: true, TokenThreshold: DefaultTokenThreshold, RetainEvents: 20}
	c.Tools.ApprovalsFile = filepath.Join(dir, "approvals.json")
	c.Audit = AuditConfig{Enabled: true, Dir: filepath.Join(dir, "audit")}
	c.Log = LogConfig{Level: "info", Dir: filepath.Join(dir, "logs"), RetainDays: 14}
	c.Checkpoints = CheckpointConfig{Enabled: true, MaxBytes: 64 * 1024 * 1024, Dir: "~/.blitz/checkpoints", MaxAgeDays: 30}
	c.Images = ImagesConfig{Enabled: true, Dir: filepath.Join(dir, "images"), MaxDimension: 1568, MaxInputMB: 20, RetainDays: 30}
	c.PDF = PDFConfig{PageSize: "auto"}
	c.Search = SearchConfig{Enabled: true, Sources: []string{"files", "documents"}, EnrichDailyLimit: 200, Graph: true, GraphMaxNodes: 50000}
	c.Audio = AudioConfig{MaxChars: DefaultAudioMaxChars}
	c.Web = WebConfig{Enabled: true, MaxBytes: DefaultWebMaxBytes, TimeoutSeconds: DefaultWebTimeoutSeconds, BrowserFallback: true}
	c.Browser = BrowserConfig{Enabled: true, Width: 1280, Height: 800, Show: "ask", Open: "ask"}
	// Prices in effect when the configuration loads: a service running
	// across a price change picks the new price up at its next restart.
	c.Pricing = DefaultPricingAt(time.Now())
}

// HealthConfig is the workspace dashboard's judge (spec_044_health): it
// rates each agent, skill, rule, guardrail, eval, workflow and worker on
// the evidence, when asked and on a schedule. Only the user's settings
// (global or a workspace's own) set it: a project may not spend the
// user's money.
type HealthConfig struct {
	// Model judges ("provider/model"; empty: the auto mode's reviewer,
	// else the default model).
	Model string `toml:"model"`
	// Schedule is when the workspace's items that changed are judged again,
	// in words or as cron ("off" or empty: only when asked). It waits for
	// a first check made by hand.
	Schedule string `toml:"schedule"`
	// MaxCostUSD is the most a scheduled check may cost, estimated
	// beforehand: one that would cost more doesn't run, and says why.
	MaxCostUSD float64 `toml:"max_cost_usd"`
}

// HarnessConfig is what the harness learns from the workspace's runs
// (spec_048_harness_learning). As [health], only the user's settings set
// it: a project may not spend the user's money.
type HarnessConfig struct {
	// ReflectSchedule is when the reflector reads the evidence on its own
	// and keeps its proposals for /reflect, in words or as cron ("off" or
	// empty, the default: only /reflect). It never changes the workspace.
	ReflectSchedule string `toml:"reflect_schedule"`
	// MaxCostUSD stops a scheduled reflection that has cost this much.
	MaxCostUSD float64 `toml:"max_cost_usd"`
	// ReflectThreshold is the evidence's score that suggests /reflect: its
	// patterns, the costly ones twice (default DefaultReflectThreshold; 0
	// never suggests it).
	ReflectThreshold int `toml:"reflect_threshold"`
}

// DefaultReflectThreshold is [harness] reflect_threshold's default.
const DefaultReflectThreshold = 5

// Defaults the tools fall back on for a setting left at 0, the same as
// DefaultConfig's, so each is defined once.
const (
	// DefaultShellTimeoutSeconds is tools.shell_timeout_seconds'.
	DefaultShellTimeoutSeconds = 120
	// DefaultMaxFileSizeBytes is tools.max_file_size_bytes'.
	DefaultMaxFileSizeBytes = 10 << 20
	// DefaultWebMaxBytes is web.max_bytes'.
	DefaultWebMaxBytes = 2 << 20
	// DefaultWebTimeoutSeconds is web.timeout_seconds', and web search's.
	DefaultWebTimeoutSeconds = 20
)

// MaxPersonalityName is how long a personality's name may be.
const MaxPersonalityName = 40

var personalityName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// ValidPersonalityName reports whether name can name a personality
// (spec_064_personality PER-11): lower-case letters, digits and -, at most
// MaxPersonalityName.
func ValidPersonalityName(name string) bool {
	return len(name) <= MaxPersonalityName && personalityName.MatchString(name)
}

// ProfileConfig is what the person tells Blitz about themselves
// (spec_064_personality PER-05): how the agent and the voice address and
// refer to them. The person's only; empty, they use gender-neutral words.
type ProfileConfig struct {
	// Name is what Blitz calls the person.
	Name string `toml:"name"`
	// Gender is the person's, as they put it; empty, it isn't assumed.
	Gender string `toml:"gender"`
	// Pronouns are the person's: "he/him", "she/her", "they/them", …
	Pronouns string `toml:"pronouns"`
}

// MaxProfileField is how long each of the profile's fields may be.
const MaxProfileField = 60
