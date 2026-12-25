package lane

import (
	"context"
	"regexp"
	"strings"
)

// ModelInfo is one catalog entry.
type ModelInfo struct {
	ID                 string `json:"id"`
	Name               string `json:"name"`
	Blurb              string `json:"blurb,omitempty"`     // 一行小介绍：社区评价 + 性能定位 + 推荐度
	Wire               string `json:"wire"`                // chat | responses | messages | systemone
	Channel            string `json:"channel,omitempty"`   // "" | "kilo" — which free source serves this id
	SystemOne          bool   `json:"systemOne,omitempty"` // decision model, not chat-capable
	Vision             bool   `json:"vision"`
	AudioInput         bool   `json:"audioInput,omitempty"`
	FileInput          bool   `json:"fileInput,omitempty"`
	Reasoning          bool   `json:"reasoning"`
	ContextWindow      int    `json:"contextWindow"`
	MaxOutput          int    `json:"maxOutput"`
	CanDisableThinking bool   `json:"canDisableThinking"`
	RegionSensitive    bool   `json:"regionSensitive"`
}

// Channel tags for the catalog's free sources. The empty channel is the
// OpenCode Zen lane itself; ChannelKilo is the keyless Kilo free pool;
// ChannelWorkBuddy is the WorkBuddy 账号渠道 (intl); ChannelCodeArts is the
// Huawei Cloud CodeArts 账号渠道, the credential-bearing fourth source.
const (
	// ChannelZen names the OpenCode Zen lane in the per-channel files and in
	// the dashboard. The catalog leaves a zen row's Channel empty (the empty
	// channel *is* zen), so this constant exists for the places that need the
	// id as a string: channels/<id>.json, the admin state, the wall.
	ChannelZen       = "zen"
	ChannelKilo      = "kilo"
	ChannelWorkBuddy = "workbuddy"
	ChannelCodeArts  = "codearts"
	ChannelZCode     = "zcode"
	ChannelTrae      = "trae"
	// ChannelQoder names the sidecar-hosted Qoder pool. It has no catalog rows
	// of its own: its models arrive as a custom provider entry the gateway
	// syncs, which is why the wall reads its state straight from the sidecar.
	ChannelQoder = "qoder"
)

var alwaysFree = map[string]bool{"union-alpha": true, "space-bunny-free": true}

var freeLaneRe = regexp.MustCompile(`(?:^|[-_])free(?:$|[-_.])`)

// IsFreeLane: is this id on the free lane? The gateway listing mixes paid and
// free ids; only these answer without a per-user key.
func IsFreeLane(modelID string) bool {
	base := BaseModelId(modelID)
	if alwaysFree[base] {
		return true
	}
	return freeLaneRe.MatchString(base)
}

type capability struct {
	match              *regexp.Regexp
	vision             bool
	audio              bool
	file               bool
	reasoning          bool
	contextWindow      int
	maxOutput          int
	canDisableThinking bool
}

// capabilities is the local baseline: contextWindow/maxOutput are the
// provider's published capacities (checked against official model pages and
// reviews, kept in sync with the blurbs below); vision is what the lane
// actually accepted under a direct probe, not what a model card claims.
// audio/file stay false until verified (a live probe or the AI tagger upgrades
// them) — an unverified modality must never receive that modality's traffic.
//
// The 2026-10-15 rows (deepseek-v4.1-flash-free, ll-alpha-free,
// nemotron-3.5-super-vl-free, glm-5.3-flash-free) are measured, not guessed:
// each was probed against the live lane with the v2 fingerprint — context by
// sweeping prompt sizes until the upstream refused, output by raising
// max_tokens until it refused, vision by sending a 1×1 PNG. Context figures
// are the largest accepted size rounded down to a sane boundary; where the
// sweep was inconclusive (glm's large requests kept drawing transient 429s)
// the row carries only what was actually proven.
var capabilities = []capability{
	{regexp.MustCompile(`^mimo.*v2\.6`), true, false, false, true, 1048576, 131072, false},
	{regexp.MustCompile(`^mimo.*v2\.5`), true, false, false, true, 1048576, 131072, false},
	{regexp.MustCompile(`^mimo`), true, false, false, true, 262144, 131072, true},
	{regexp.MustCompile(`^muse.?spark`), true, false, false, true, 1048576, 943718, true},
	{regexp.MustCompile(`^step`), false, false, false, true, 1000000, 64000, true},
	{regexp.MustCompile(`^nemotron.*super.?vl`), true, false, false, true, 1048576, 262144, true},
	{regexp.MustCompile(`^nemotron`), false, false, false, true, 128000, 32768, true},
	{regexp.MustCompile(`^ling`), false, false, false, true, 262144, 32768, true},
	{regexp.MustCompile(`^space.?bunny`), true, false, false, true, 1048576, 65536, true},
	{regexp.MustCompile(`^union`), true, false, false, false, 262144, 131072, true},
	{regexp.MustCompile(`^deepseek.*v4\.1`), true, false, false, true, 1048576, 262144, true},
	{regexp.MustCompile(`^deepseek`), false, false, false, true, 1048576, 65536, true},
	{regexp.MustCompile(`^ll.?alpha`), true, false, false, true, 1048576, 131072, true},
	{regexp.MustCompile(`^glm`), false, false, false, true, 524288, 262144, true},
	{regexp.MustCompile(`^longcat`), true, false, false, true, 1048576, 262144, true},
	{regexp.MustCompile(`^fledge`), false, false, false, true, 131072, 32768, true},
	{regexp.MustCompile(`^jev`), false, false, false, false, 32768, 4096, true},
}

// regionSensitiveRes marks models a CN egress cannot reach: the upstream
// answers RegionError rather than a quota refusal, and routing to them just
// wastes a turn. beam-free refused from a CN probe on 2026-10-15.
var regionSensitiveRes = []*regexp.Regexp{
	regexp.MustCompile(`^muse.?spark`),
	regexp.MustCompile(`^beam`),
}

var displayNames = map[string]string{
	"mimo-v2.6-flash-free":            "MiMo V2.6 Flash",
	"mimo-v2.5-free":                  "MiMo V2.5",
	"muse-spark-1.3-contributor-free": "Muse Spark 1.3",
	"muse-spark-1.2-contributor-free": "Muse Spark 1.2",
	"nemotron-3-ultra-free":           "Nemotron 3 Ultra",
	"nemotron-3.5-lightning-free":     "Nemotron 3.5 Lightning",
	"nemotron-3.5-super-vl-free":      "Nemotron 3.5 Super VL",
	"ling-3.0-flash-fin-free":         "Ling 3.0 Flash Fin",
	"space-bunny-free":                "Space Bunny",
	"union-alpha":                     "Union Alpha",
	"deepseek-v4-flash-free":          "DeepSeek V4 Flash",
	"deepseek-v4.1-flash-free":        "DeepSeek V4.1 Flash",
	"ll-alpha-free":                   "LL Alpha",
	"glm-5.3-flash-free":              "GLM 5.3 Flash",
	"beam-free":                       "Beam",
	"jev-1.13-free":                   "Jev 1.13",
}

// blurbs are curated one-liners (community reviews + benchmarks, GPT series as
// the reference point) shown on the model page. Sources: Artificial Analysis
// 智能指数, Code Arena, SemiAnalysis, r/opencode, opencode.ai 用量榜.
var blurbs = map[string]string{
	"mimo-v2.6-flash-free":            "Xiaomi's open-source flagship: first on the open-weight intelligence index, top ten on Code Arena, close to a GPT-5 class workhorse overall, 1M context. Overall pick ★★★★★ (default workhorse)",
	"mimo-v2.5-free":                  "Xiaomi's previous flagship, 1M context and steady on agent work; between GPT-4.5 and 5, now fully replaced by V2.6. Pick ★★★ (backup)",
	"muse-spark-1.3-contributor-free": "Meta's coding-specialised model, officially positioned against GPT-5.6 Sol with a high coding ceiling, but the CN egress is blocked by the region gate in testing. Pick ★★★★ (turn on with an overseas egress)",
	"muse-spark-1.2-contributor-free": "Muse Spark's previous coding model, also GPT-5 class; the CN egress is region-restricted. Pick ★★★",
	"nemotron-3-ultra-free":           "NVIDIA's open-source flagship, middling reputation (SemiAnalysis rates it below the top Chinese open-source tier), around GPT-4.5 level; the steadiest direct connection from China. Pick ★★★ (steady backup)",
	"nemotron-3.5-lightning-free":     "Nemotron 3.5 light edition, good for quick questions and short tasks, around GPT-4.5 level. Pick ★★★",
	"ling-3.0-flash-fin-free":         "Ant Ling 3.0 Flash: 256K context, open weights, light and reliable, roughly between GPT-4.5 and 5. Pick ★★★★",
	"ling-3.1-flash-free":             "Ant Ling 3.1 refresh on the same light, quick line; everyday tasks run smoothly. Pick ★★★★",
	"space-bunny-free":                "An anonymous 1M-context model, first on OpenCode's usage chart (63T tokens a week) with a good community reputation; its origin is undisclosed. Pick ★★★★☆",
	"union-alpha":                     "A free model the r/opencode community keeps recommending, roughly GPT-4.5+ overall. Pick ★★★★",
	"deepseek-v4-flash-free":          "DeepSeek V4 Flash: built for speed, first token 40-60% faster and ~214 tok/s output, 1M context; the vendor claims it beats their own Pro across the board, GPT-5 class overall. Pick ★★★★★ (speed king)",
	"deepseek-v4.1-flash-free":        "DeepSeek V4.1 Flash: a new flagship with a 10-15 day listing, measured at 1M+ context and a 256K output limit, accepts image input, and is one of the most generous models in the free lane for both context and output. Pick ★★★★★ (first choice for long documents and big outputs)",
	"ll-alpha-free":                   "A free model of unknown origin, measured at 1M context, 128K output and image input; capabilities aren't calibrated, so treat it as between GPT-4.5 and 5. Pick ★★★ (worth a try)",
	"nemotron-3.5-super-vl-free":      "NVIDIA's multimodal edition (VL = Vision-Language): measured at 1M context, 256K output, accepts images; handles both images and long documents. Pick ★★★★ (multimodal value)",
	"glm-5.3-flash-free":              "Zhipu GLM 5.3 Flash light edition, measured with a 256K output limit; during testing the upstream intermittently returned 429 (Endpoint unavailable), so availability swings. Pick ★★★ (check state before using)",
	"beam-free":                       "A newly listed model, but the CN egress is blocked outright by the upstream's region gate (RegionError); only an overseas egress can use it. Pick ★★ (turn on with an overseas egress)",
	"longcat-2.5-preview-free":        "Meituan LongCat 2.5 preview: trillion-scale dynamic sparse MoE, million-token context, trained end to end on domestic compute. Pick ★★★★",
	"fledge-alpha-free":               "A newly listed unknown face with few community reviews; treat it as GPT-4.5 class for now. Pick ★★★ (worth a try)",
	"jev-1.13-free":                   "TypeSafe AI's System One decision model: answers only three kinds of structured decisions (choice/score/noul) and generates no content, serving as an intent/emotion layer for agents. Pick ★★ (don't use it for chat)",
}

// DisplayModelName turns a bare upstream id into something a picker can show.
func DisplayModelName(modelID string) string {
	base := BaseModelId(modelID)
	if n, ok := displayNames[base]; ok {
		return n
	}
	words := strings.FieldsFunc(base, func(r rune) bool {
		return r == '-' || r == '_' || r == '.'
	})
	for i, w := range words {
		if len(w) > 0 && !(w[0] >= '0' && w[0] <= '9') {
			words[i] = strings.ToUpper(w[:1]) + w[1:]
		}
	}
	return strings.Join(words, " ")
}

func capabilitiesFor(base string) capability {
	for _, c := range capabilities {
		if c.match.MatchString(base) {
			return c
		}
	}
	// Nothing is known about this model, so nothing is claimed: a guessed
	// reasoning:true showed up on the model page as a verified 思考 badge.
	return capability{vision: false, audio: false, file: false, reasoning: false, contextWindow: 131072, maxOutput: 32768, canDisableThinking: true}
}

// CapabilityMatched reports whether the local table states anything about a
// model — false means capabilitiesFor() answered with its defaults.
func CapabilityMatched(base string) bool {
	for _, c := range capabilities {
		if c.match.MatchString(base) {
			return true
		}
	}
	return false
}

// BuildCatalog merges the upstream listing with the local capability table,
// keeping listing order and deduplicating by base id.
func BuildCatalog(ids []string) []ModelInfo {
	seen := map[string]bool{}
	entries := []ModelInfo{}
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id == "" || !IsFreeLane(id) {
			continue
		}
		base := BaseModelId(id)
		if seen[base] {
			continue
		}
		seen[base] = true
		caps := capabilitiesFor(base)
		wire := "chat"
		if WireFor(base) != "chat" {
			wire = WireFor(base)
		}
		regionSensitive := false
		for _, re := range regionSensitiveRes {
			if re.MatchString(base) {
				regionSensitive = true
			}
		}
		entries = append(entries, ModelInfo{
			ID:                 base,
			Name:               DisplayModelName(base),
			Blurb:              blurbs[base],
			Wire:               wire,
			SystemOne:          wire == "systemone",
			Vision:             caps.vision,
			AudioInput:         caps.audio,
			FileInput:          caps.file,
			Reasoning:          caps.reasoning,
			ContextWindow:      caps.contextWindow,
			MaxOutput:          caps.maxOutput,
			CanDisableThinking: caps.canDisableThinking,
			RegionSensitive:    regionSensitive,
		})
	}
	return entries
}

// FallbackCatalogIDs covers a cold start with no network. Mirrors the live
// free roster as of 2026-10-15 (mimo-v2.5 / ling-3.0-flash-fin / nemotron-3-ultra
// / deepseek-v4-flash have since left the upstream listing).
var FallbackCatalogIDs = []string{
	"mimo-v2.6-flash-free", "deepseek-v4.1-flash-free", "space-bunny-free",
	"nemotron-3.5-lightning-free", "nemotron-3.5-super-vl-free",
	"ll-alpha-free", "glm-5.3-flash-free", "longcat-2.5-preview-free",
	"muse-spark-1.3-contributor-free", "muse-spark-1.2-contributor-free",
	"union-alpha", "beam-free", "jev-1.13-free",
}

// ListingMeta is one upstream model row: its id plus whatever the provider
// itself declares about it. Zero bools mean "not stated" unless the matching
// *Declared flag says otherwise.
type ListingMeta struct {
	ID             string `json:"id"`
	Name           string `json:"name,omitempty"` // the provider's own display name
	ContextWindow  int    `json:"contextWindow,omitempty"`
	MaxOutput      int    `json:"maxOutput,omitempty"`
	Vision         bool   `json:"vision,omitempty"`
	Audio          bool   `json:"audio,omitempty"`
	File           bool   `json:"file,omitempty"`
	Reasoning      bool   `json:"reasoning,omitempty"`
	InputDeclared  bool   `json:"inputDeclared,omitempty"`  // input_modalities were stated
	OutputDeclared bool   `json:"outputDeclared,omitempty"` // output_modalities were stated

	// Efforts are the thinking rungs the provider publishes for this model, in
	// the provider's own naming, lightest first. EffortDefault is whichever of
	// them the provider turns on when the caller states nothing. Both empty
	// means the listing said nothing about thinking levels — the gateway then
	// falls back to its own budget ladder instead of claiming rungs the
	// upstream has never heard of.
	Efforts       []string `json:"efforts,omitempty"`
	EffortDefault string   `json:"effortDefault,omitempty"`
}

// dig walks a decoded-JSON path: a string step is an object key, an int step
// indexes an array. Any missing or mis-typed step yields nil.
func dig(v any, path ...any) any {
	cur := v
	for _, step := range path {
		switch s := step.(type) {
		case string:
			obj, ok := cur.(map[string]any)
			if !ok {
				return nil
			}
			cur = obj[s]
		case int:
			list, ok := cur.([]any)
			if !ok || s >= len(list) {
				return nil
			}
			cur = list[s]
		}
		if cur == nil {
			return nil
		}
	}
	return cur
}

func numberAt(v any, path ...any) int {
	if n, ok := dig(v, path...).(float64); ok && n > 0 {
		return int(n)
	}
	return 0
}

func stringAt(v any, path ...any) string {
	s, _ := dig(v, path...).(string)
	return s
}

// firstString returns the first key that holds a non-empty string.
func firstString(row map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := row[k].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

// applyModalitySchema reads the per-modality declaration shape some providers
// publish (schema_version 2.4 style): input_modalities carries the context
// window and the accepted media types, output_modalities carries the output cap
// and whether a reasoning switch exists. Absent the block, nothing is claimed —
// an unlisted modality is then "unknown", not "refused".
func applyModalitySchema(row map[string]any, meta *ListingMeta) {
	if inputs, ok := row["input_modalities"].([]any); ok {
		meta.InputDeclared = true
		for _, item := range inputs {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			switch strings.ToLower(stringAt(m, "type")) {
			case "image":
				meta.Vision = true
			case "audio":
				meta.Audio = true
			case "file", "document", "pdf":
				meta.File = true
			}
			if n := numberAt(m, "supported_inputs", "max_context_length", "value"); n > 0 && meta.ContextWindow == 0 {
				meta.ContextWindow = n
			}
		}
	}
	outputs, ok := row["output_modalities"].([]any)
	if !ok {
		return
	}
	meta.OutputDeclared = true
	for _, item := range outputs {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if dig(m, "supported_parameters", "reasoning") != nil {
			meta.Reasoning = true
		}
		n := numberAt(m, "max_length", "value")
		if n == 0 {
			n = numberAt(m, "supported_parameters", "max_tokens", "max")
		}
		if n > 0 && meta.MaxOutput == 0 {
			meta.MaxOutput = n
		}
	}
}

// Declared-capacity field names seen in the wild: NVIDIA NIM splits input and
// output caps, OpenRouter publishes one total window plus a completion cap.
// Order is a preference — an input cap is the tighter, more honest bound for
// routing than a viewer-wide token allowance.
var (
	declaredContextKeys = []string{"max_input_tokens", "context_length", "viewer_total_token_limit", "context_window"}
	declaredOutputKeys  = []string{"max_output_tokens", "max_completion_tokens"}
)

func declaredInt(row map[string]any, keys ...string) int {
	for _, k := range keys {
		// encoding/json numbers everything as float64.
		if n, ok := row[k].(float64); ok && n > 0 {
			return int(n)
		}
	}
	return 0
}

// listingRows returns the model rows of a listing payload, or nil when the
// payload carries no recognisable list.
func listingRows(payload map[string]any) []any {
	if d, ok := payload["data"].([]any); ok {
		return d
	}
	if d, ok := payload["models"].([]any); ok {
		return d
	}
	return nil
}

// ParseListingMeta reads the listing keeping each row's declared capacities.
// Rows without an id are dropped; rows without numbers are kept, so a caller
// can tell "the provider published nothing" apart from "the provider was
// unreachable".
func ParseListingMeta(payload map[string]any) []ListingMeta {
	rows := []ListingMeta{}
	for _, row := range listingRows(payload) {
		switch t := row.(type) {
		case string:
			if id := strings.TrimSpace(t); id != "" {
				rows = append(rows, ListingMeta{ID: id})
			}
		case map[string]any:
			id, _ := t["id"].(string)
			id = strings.TrimSpace(id)
			if id == "" {
				continue
			}
			rows = append(rows, ListingMeta{
				ID:            id,
				Name:          firstString(t, "name", "display_name"),
				ContextWindow: declaredInt(t, declaredContextKeys...),
				MaxOutput:     declaredInt(t, declaredOutputKeys...),
			})
			applyModalitySchema(t, &rows[len(rows)-1])
		}
	}
	return rows
}

// ParseListing accepts {"data":[{"id":…}]}, {"models":[…]} or a bare array.
func ParseListing(payload map[string]any) []string {
	ids := []string{}
	for _, row := range listingRows(payload) {
		switch t := row.(type) {
		case string:
			ids = append(ids, t)
		case map[string]any:
			if id, ok := t["id"].(string); ok && id != "" {
				ids = append(ids, id)
			}
		}
	}
	return ids
}

// FetchListing pulls the authoritative id set from the gateway.
func FetchListing(ctx context.Context) ([]string, error) {
	var payload map[string]any
	err := GetJSON(ctx, "/zen/v1/models", SessionForConversation("catalog:zen-gate"), MintRequestId(0), &payload)
	if err != nil {
		return nil, err
	}
	return ParseListing(payload), nil
}
