package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// dispatchRequest carries everything about a public request that stays constant
// while the gateway fails over between candidates.
type dispatchRequest struct {
	Headers       http.Header
	ContentType   string
	DeferFailures bool
	RequestID     string
	Started       time.Time
	Endpoint      string
	// PublicMode is the protocol the caller spoke: messageModeChat,
	// messageModeResponses or messageModeAnthropic.
	PublicMode         string
	Alias              string
	Raw                []byte
	Public             map[string]any
	Stream             bool
	IncludeOpenAIUsage bool
	// MaxWait is how long the limiter may block waiting for capacity.
	MaxWait time.Duration
}

// dispatchState holds the compatibility repairs learned while serving one
// request. They are reapplied to every later attempt, including attempts against
// a different provider, because the offending field came from the caller.
type dispatchState struct {
	Scoped   map[string]compatibilityScope
	Removed  []string
	Replaced map[string]string
	// RemovedItemFields holds fields rejected from inside a turn rather than from
	// the top level of the request — see compat_item_fields.go. Kept apart from
	// Removed because the two are applied by different code: one deletes a key
	// from the payload, the other from every item of an array inside it.
	RemovedItemFields []itemFieldStrip
	// MinOutputTokens holds, per model, the reply budget a starved attempt
	// proved too small during this request — see reply_budget.go.
	MinOutputTokens map[string]int64
	// DetachReplayedIDs holds the model IDs whose provider refused a replayed
	// message id's pairing during this request — see replayed_ids.go.
	DetachReplayedIDs map[string]bool
	// NativeResponsesUnavailable holds the model IDs whose provider answered 404
	// at /responses during this request. A provider that never implemented the
	// endpoint rejects every model the same way, so the retry translates to Chat
	// Completions instead of asking a second time.
	NativeResponsesUnavailable map[string]bool
	// PreferNativeResponses holds the model IDs whose provider rejected a Chat
	// Completions request by naming /responses. An observed 404 always wins over
	// this inferred preference, so a model in both maps is planned as Chat.
	PreferNativeResponses map[string]bool
}

// upstreamPlan is one candidate's translated view of the public request.
type upstreamPlan struct {
	PrivateUsage     bool
	NativeOpenRouter bool
	ContentType      string
	Recovered        bool
	// Payload is the decoded body that produced Encoded. Compatibility repairs
	// inspect it to decide which field an upstream rejected.
	Payload       map[string]any
	Encoded       []byte
	Path          string
	Format        string
	Translated    bool
	InputEstimate int64
	TokenCost     int64
	Removed       []string
	Replaced      map[string]string
	// SwitchedToResponses marks a plan that reached /responses only because the
	// provider asked for it, so the answer can say so in a response header.
	SwitchedToResponses bool
	// ReplyFloor is the raised reply budget this plan carries after a starved
	// attempt, so a success can prove the number worth remembering.
	ReplyFloor int64
	// ResponsesUnavailable carries the learned 404 into the attempt, which stops
	// it from reading a Chat rejection as an invitation to try /responses again.
	ResponsesUnavailable bool
}

// attemptOutcome reports what a single upstream attempt did. Done means the
// client response is already written and the request is finished; any other
// outcome means nothing was written and the next candidate may be tried.
type attemptOutcome struct {
	Done bool
	// ResponseComplete records successful delivery before accounting and lease
	// cleanup. A later disconnect must not overwrite that completed response.
	ResponseComplete  bool
	Record            AttemptRecord
	Status            int
	ErrorCode         string
	ErrorMessage      string
	ResponseBody      []byte
	UpstreamRequestID string
	Truncated         bool
	InputTokens       int64
	OutputTokens      int64
	// LearnedStrip and LearnedReplace carry compatibility repairs discovered on
	// this attempt. The caller folds them into dispatchState and rebuilds every
	// candidate's plan, so the repair survives a switch to another provider.
	LearnedStrip   []string
	LearnedReplace map[string]string
	// LearnedItemStrip carries a field the provider rejected from inside a turn.
	// Its zero value means nothing was learned, which is why it is a value rather
	// than a slice: at most one path is named per rejection.
	LearnedItemStrip itemFieldStrip
	// LearnedReplyFloor carries the reply budget the next attempt must allow,
	// after this one came back with nothing visible in it. Zero means the
	// budget was enough.
	LearnedReplyFloor int64
	// LearnedDetachIDs reports that the provider refused a replayed message
	// id's pairing, so later plans send the turns without their ids.
	LearnedDetachIDs bool
	// ResetSkips clears the per-request skip set, because a request-shape
	// failure is not the credential's fault.
	ResetSkips bool
	// NativeResponsesMissing reports that this candidate's provider has no
	// /responses endpoint, so every later plan for that model translates to Chat
	// Completions.
	NativeResponsesMissing bool
	// NativeResponsesPreferred reports that the provider rejected this request at
	// Chat Completions and named /responses, so every later plan for that model
	// is translated up into the Responses endpoint instead.
	NativeResponsesPreferred bool
	// Compatibility marks that this attempt consumed a compatibility retry.
	Compatibility bool
}

// buildPlan translates the caller's request into the shape one candidate's
// provider expects. Model-wise pools can mix Anthropic and OpenAI providers
// behind the same public alias, so every attempt gets its own translation.
func (s *Server) buildPlan(ctx context.Context, req dispatchRequest, route routeRuntime, state dispatchState) (upstreamPlan, error) {
	if isOpenRouterProvider(route.Provider) {
		return s.openRouterPlan(ctx, req, route)
	}
	if s.owner != nil && isDealQubaxImage(route, req) {
		payload := cloneRequest(req.Public)
		payload["model"] = route.Model.UpstreamModel
		encoded, err := json.Marshal(payload)
		return upstreamPlan{Payload: payload, Encoded: encoded, Path: "/images/generations", Format: "openai", ContentType: "application/json"}, err
	}
	if state.Scoped != nil {
		scope := state.Scoped[route.Model.ID]
		state.Removed, state.Replaced, state.RemovedItemFields = scope.Removed, scope.Replaced, scope.Items
	}
	format := route.Provider.APIFormat
	if isOpenCodeZenURL(route.Provider.BaseURL) {
		format = "openai"
	}
	if format == "" {
		format = "openai"
	}
	plan := upstreamPlan{
		Format:               format,
		Replaced:             map[string]string{},
		ResponsesUnavailable: state.NativeResponsesUnavailable[route.Model.ID],
	}
	if req.PublicMode == messageModeAudio {
		if !audioRouteSupports(route, req.Endpoint) {
			return upstreamPlan{}, fmt.Errorf("model does not support %s", req.Endpoint)
		}
		plan.Path = "/" + req.Endpoint
		plan.Payload = cloneRequest(req.Public)
		var err error
		plan.Encoded, plan.ContentType, err = encodeAudioRequest(req, upstreamModelForProvider(route.Provider, route.Model.UpstreamModel))
		if err != nil {
			return upstreamPlan{}, err
		}
		// Audio bytes and duration are not text tokens. Reserve RPM and a provider
		// slot without inventing a text-token charge for an audio upload.
		if req.Endpoint == "audio/speech" {
			text, _ := req.Public["input"].(string)
			plan.InputEstimate = estimateInputTokens([]byte(text), route.Model.Tokenizer)
			plan.TokenCost = plan.InputEstimate
		}
		return plan, nil
	}
	payload := cloneRequest(req.Public)
	var err error
	if req.PublicMode == messageModeEmbeddings {
		if format == "anthropic" || !route.Model.SupportsEmbeddings {
			return upstreamPlan{}, fmt.Errorf("model does not support embeddings")
		}
		plan.Path = "/embeddings"
		plan.InputEstimate = estimateInputTokens(req.Raw, route.Model.Tokenizer)
		plan.TokenCost = plan.InputEstimate
		payload["model"] = upstreamModelForProvider(route.Provider, route.Model.UpstreamModel)
		plan.Payload = payload
		plan.Encoded, err = json.Marshal(payload)
		return plan, err
	}

	// Provider-wide policy takes precedence over saved per-model flags. Public
	// protocol translation still happens below, including tools and reasoning.
	switch providerInferenceEndpoint(route.Provider) {
	case "responses":
		route.Model.SupportsChat, route.Model.SupportsResponses = false, true
	case "chat":
		route.Model.SupportsChat, route.Model.SupportsResponses = true, false
	}
	switch {
	case format == "anthropic" && req.PublicMode == messageModeAnthropic:
		plan.Path = "/messages"
	case format == "anthropic":
		chat := payload
		if req.PublicMode == messageModeResponses {
			var lost []string
			if chat, lost, err = translateResponsesRequest(payload); err != nil {
				return upstreamPlan{}, err
			}
			plan.Removed = lost
		}
		var dropped []string
		if payload, dropped, err = translateChatRequestToAnthropic(chat); err != nil {
			return upstreamPlan{}, err
		}
		plan.Removed = appendUniqueStrings(plan.Removed, dropped...)
		plan.Path = "/messages"
		plan.Translated = true
	case req.PublicMode == messageModeAnthropic && servesNativeResponses(route, state) &&
		(!route.Model.SupportsChat || prefersNativeResponses(route, state)):
		// A route that publishes only Responses can still answer an Anthropic
		// caller: the request crosses through Chat's shape into Responses, and the
		// answer crosses back. Refusing here was the last protocol dead end. A
		// chat-capable route arrives here once its provider has asked for
		// /responses, because the Chat endpoint rejects the request outright.
		chat, dropped, chatErr := translateAnthropicRequestToChat(payload)
		if chatErr != nil {
			return upstreamPlan{}, chatErr
		}
		responses, lost, responsesErr := translateChatRequestToResponses(chat)
		if responsesErr != nil {
			return upstreamPlan{}, responsesErr
		}
		payload = responses
		plan.Removed = appendUniqueStrings(dropped, lost...)
		plan.Path = "/responses"
		plan.Translated = true
		// Reaching this arm with a chat-capable route means the learned
		// preference, not the route's own shape, chose the endpoint.
		plan.SwitchedToResponses = route.Model.SupportsChat
	case req.PublicMode == messageModeAnthropic:
		var dropped []string
		if payload, dropped, err = translateAnthropicRequestToChat(payload); err != nil {
			return upstreamPlan{}, err
		}
		plan.Removed = dropped
		plan.Path = "/chat/completions"
		plan.Translated = true
	case req.PublicMode == messageModeResponses && servesNativeResponses(route, state):
		plan.Path = "/responses"
		// A route that never claimed Responses is here only because the provider
		// asked for the endpoint, which spares this caller the Chat translation.
		plan.SwitchedToResponses = !route.Model.SupportsResponses
	case req.PublicMode == messageModeResponses:
		var dropped []string
		if payload, dropped, err = translateResponsesRequest(payload); err != nil {
			return upstreamPlan{}, err
		}
		plan.Removed = dropped
		plan.Path = "/chat/completions"
		plan.Translated = true
	case servesNativeResponses(route, state) && (!route.Model.SupportsChat || prefersNativeResponses(route, state)):
		// The upstream serves only Responses, or it has rejected this model's Chat
		// requests and named /responses, so a Chat caller's request is translated
		// up into it rather than rejected as an unsupported endpoint.
		var dropped []string
		if payload, dropped, err = translateChatRequestToResponses(payload); err != nil {
			return upstreamPlan{}, err
		}
		plan.Removed = dropped
		plan.Path = "/responses"
		plan.Translated = true
		plan.SwitchedToResponses = route.Model.SupportsChat
	default:
		plan.Path = "/chat/completions"
	}

	reasoningEndpoint := plan.wireEndpoint()
	if plan.Format == "anthropic" {
		reasoningEndpoint = "messages"
	}
	applyReasoningControl(payload, req.Public, route, reasoningEndpoint)
	if isNVIDIAGLMFlash(route, plan.Path) {
		applyGLMDefaults(payload, &plan)
	}
	plan.Removed = appendUniqueStrings(plan.Removed, stripTopLevelParameters(payload, route.Model.StripParameters)...)
	plan.Removed = appendUniqueStrings(plan.Removed, stripTopLevelParameters(payload, s.learnedCompatibilityParameters(ctx, route.Model.ID))...)
	plan.Removed = appendUniqueStrings(plan.Removed, stripTopLevelParameters(payload, state.Removed)...)
	// Nested strips run after the translations above, because a translated plan
	// builds its own turn objects and the caller's extension never reaches them —
	// there is nothing to delete, and stripItemFields says so by removing nothing.
	plan.Removed = appendUniqueStrings(plan.Removed, stripItemFields(payload, s.learnedItemFieldStrips(ctx, route.Model.ID))...)
	plan.Removed = appendUniqueStrings(plan.Removed, stripItemFields(payload, state.RemovedItemFields)...)
	// The conversation's labels are spoken in the wire's own vocabulary, last,
	// on the exact body about to be encoded — whichever arm above built it. A
	// passthrough body carries whatever the caller's history holds, and the
	// translations are not immune either: the chat tool turn crosses into a
	// tool_result block with its content copied whole (anthropic_translate.go),
	// caller's labels included. Both were rejected in production by the same
	// conversation, replayed against a different protocol's model after a
	// mid-chat switch — which is the thing this gateway exists to allow. See
	// relabel_content.go.
	shape := conversationShape(format, plan.Path)
	relabeled := relabelConversation(payload, shape)
	if dropMisplacedStreamOptions(payload, shape) {
		plan.Removed = appendUniqueStrings(plan.Removed, "stream_options")
	}
	// Replayed ids leave the turns once a provider has refused their pairing —
	// see replayed_ids.go. Only the Responses wire carries them.
	if shape == "responses" &&
		(state.DetachReplayedIDs[route.Model.ID] || s.learnedDetachReplayedIDs(ctx, route.Model.ID)) &&
		stripReplayedItemIDs(payload) {
		plan.Removed = appendUniqueStrings(plan.Removed, "input[].id")
	}
	learned := s.learnedCompatibilityReplacements(ctx, route.Model.ID, plan.wireEndpoint())
	if learned == nil {
		// A Redis outage returns no learned repairs at all, and writing this
		// request's own repairs into that nil map would panic mid-flight.
		learned = map[string]string{}
	}
	for from, to := range state.Replaced {
		learned[from] = to
	}
	plan.Replaced = applyCompatibilityReplacements(payload, learned)
	for from, to := range relabeled {
		plan.Replaced[from] = to
	}
	// A model's earlier tool call can be replayed with empty, truncated or fenced
	// arguments. Strict providers reject the whole request with "arguments must be
	// valid JSON". Normalize the wire body after every protocol translation so
	// Chat, Responses and mixed-provider pools all receive valid call history.
	for _, path := range normalizeInvalidToolArguments(payload) {
		plan.Replaced[path] = emptyToolArguments
	}
	normalizeToolSchemas(payload)
	plan.Removed = appendUniqueStrings(plan.Removed, stripKnownUnsupportedGPTOSSFields(payload, route, plan.Path)...)

	if isNVIDIAKimiChat(route, plan.Path) {
		plan.Removed = appendUniqueStrings(plan.Removed, stripTopLevelParameters(payload,
			[]string{"top_p", "frequency_penalty", "presence_penalty", "n"})...)
		var temperature float64
		switch value := payload["temperature"].(type) {
		case json.Number:
			temperature, _ = value.Float64()
		case float64:
			temperature = value
		}
		if temperature < 0 || temperature > 1 {
			temperature = min(1, max(0, temperature))
			payload["temperature"] = temperature
			plan.Replaced["temperature"] = strconv.FormatFloat(temperature, 'f', -1, 64)
		}
	}

	// The reply floors, read before the caps are filled so "the caller set no
	// cap" still means what it says — see reply_budget.go. The learned floor
	// only stands in where the route default would; the in-request floor was
	// proved necessary moments ago by a reply with nothing visible in it, so it
	// overrides even a cap the caller chose.
	callerCapped := payloadCarriesOutputCap(payload)
	applyCatalogReplyBudget(payload, route, plan.wireEndpoint())
	if format == "anthropic" {
		if numberAsInt64(payload["max_tokens"]) <= 0 {
			payload["max_tokens"] = route.Model.DefaultMaxOutputTokens
		}
	} else {
		input, _ := prepareTokenReservation(
			payload, plan.wireEndpoint(),
			route.Model.DefaultMaxOutputTokens, route.Model.Tokenizer, req.Raw,
		)
		plan.InputEstimate = input
	}
	if !callerCapped {
		applyReplyFloor(payload, format, plan.wireEndpoint(), s.learnedReplyFloor(ctx, route.Model.ID))
	}
	if floor := state.MinOutputTokens[route.Model.ID]; floor > 0 && applyReplyFloor(payload, format, plan.wireEndpoint(), floor) {
		plan.ReplyFloor = floor
	}
	if format == "anthropic" {
		plan.InputEstimate = estimateInputTokens(req.Raw, route.Model.Tokenizer)
	}
	plan.TokenCost = plan.InputEstimate + currentOutputCap(payload, format, plan.wireEndpoint())
	payload["model"] = upstreamModelForProvider(route.Provider, route.Model.UpstreamModel)
	plan.Payload = payload
	if plan.Encoded, err = json.Marshal(payload); err != nil {
		return upstreamPlan{}, err
	}
	return plan, nil
}

// servesNativeResponses reports whether a request may be sent to the provider's
// own /responses endpoint. A route configured for native Responses against a
// provider that has since answered 404 there is translated to Chat Completions
// instead, because asking again can only fail the same way. A provider that
// rejected Chat Completions by naming /responses counts as well: its own error
// is better evidence than the route's unverified configuration.
func servesNativeResponses(route routeRuntime, state dispatchState) bool {
	if endpoint := providerInferenceEndpoint(route.Provider); endpoint != "auto" {
		return endpoint == "responses"
	}
	if state.NativeResponsesUnavailable[route.Model.ID] {
		return false
	}
	return route.Model.SupportsResponses || state.PreferNativeResponses[route.Model.ID]
}

// prefersNativeResponses reports whether the provider asked for /responses for
// this model. An observed 404 outranks the request, so a model in both maps is
// planned as Chat Completions.
func prefersNativeResponses(route routeRuntime, state dispatchState) bool {
	if endpoint := providerInferenceEndpoint(route.Provider); endpoint != "auto" {
		return endpoint == "responses"
	}
	return state.PreferNativeResponses[route.Model.ID] && !state.NativeResponsesUnavailable[route.Model.ID]
}

// wireEndpoint names the upstream endpoint for compatibility learning, which is
// keyed per endpoint shape rather than per public protocol.
func (p upstreamPlan) wireEndpoint() string {
	if isAudioPath(p.Path) {
		return strings.TrimPrefix(p.Path, "/")
	}
	if p.Path == "/embeddings" {
		return "embeddings"
	}
	if p.Path == "/responses" {
		return "responses"
	}
	return "chat"
}

// routeSupportsRequest reports whether a route can serve the caller's protocol.
// Every protocol can now be translated into every other, so the only route that
// cannot serve is one whose upstream publishes no usable endpoint at all. A
// caller's choice of protocol is no longer a reason to refuse.
func routeSupportsRequest(route routeRuntime, req dispatchRequest) bool {
	if isOpenRouterProvider(route.Provider) {
		return openRouterSupports(route, req)
	}
	if req.PublicMode == messageModeAudio {
		return audioRouteSupports(route, req.Endpoint)
	}
	if audioModelType(route.Model.UpstreamModel, route.Model.CapabilityProfile["model_type"]) != "" {
		return false
	}
	if req.PublicMode == messageModeEmbeddings {
		return route.Provider.APIFormat != "anthropic" && route.Model.SupportsEmbeddings
	}
	if route.Provider.APIFormat == "anthropic" {
		return route.Model.SupportsMessages || route.Model.SupportsChat || route.Model.SupportsResponses
	}
	if endpoint := providerInferenceEndpoint(route.Provider); endpoint == "chat" || endpoint == "responses" {
		return !route.Model.SupportsEmbeddings
	}
	return route.Model.SupportsChat || route.Model.SupportsResponses
}
