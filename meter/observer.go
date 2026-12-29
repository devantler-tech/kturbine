package meter

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/devantler-tech/kturbine/cascade"
)

// observer reads the usage from an answer that passes by. Without a complete,
// final usage it fully understands, it knows nothing.
type observer struct {
	protocol Protocol
	model    string
	changed  bool // any event named a different model
	stream   bool
	buffer   []byte
	seen     usage
	hasInput bool // Messages may report input only in the first event
	final    bool
	unclear  bool
	ended    bool // the answer is whole, even if its cost is not clear
	over     bool // nothing more can follow, so a broken line no longer matters
	failed   bool // the provider said it could not finish
	cut      bool // the answer reached its output limit
}

const maxAnswer = 32 << 20

// Write never fails: an answer it cannot read only stays charged in full.
func (o *observer) Write(p []byte) (int, error) {
	o.buffer = append(o.buffer, p...)
	for o.stream {
		end := bytes.IndexByte(o.buffer, '\n')
		if end < 0 {
			break
		}
		o.event(o.buffer[:end])
		o.buffer = o.buffer[end+1:]
	}
	if len(o.buffer) > maxAnswer {
		o.buffer, o.unclear = nil, true
	}
	return len(p), nil
}

func (o *observer) usage(readErr error) (usage, bool) {
	o.event(o.buffer)
	o.buffer = nil
	// Codex can leave after the final event. A failure inside an HTTP
	// success can have counts too, but they may be partial.
	o.ended = o.ended && (readErr == nil || o.over)
	return o.seen, o.ended && o.final && !o.unclear && !o.failed && !o.changed
}

type reason struct {
	Reason string `json:"reason"`
}

type envelope struct {
	Model  string          `json:"model"`
	Type   string          `json:"type"`
	Object string          `json:"object"`
	Tier   string          `json:"service_tier"`
	Usage  json.RawMessage `json:"usage"`
	Stop   string          `json:"stop_reason"`
	Status string          `json:"status"`
	// Delta is an object in one protocol and a text in the other.
	Delta   json.RawMessage `json:"delta"`
	Cut     reason          `json:"incomplete_details"`
	Message struct {
		Model string          `json:"model"`
		Usage json.RawMessage `json:"usage"`
	} `json:"message"`
	Response struct {
		Model string          `json:"model"`
		Tier  string          `json:"service_tier"`
		Cut   reason          `json:"incomplete_details"`
		Usage json.RawMessage `json:"usage"`
	} `json:"response"`
}

// event reads one server-sent event, or a whole answer that was not streamed.
func (o *observer) event(raw []byte) {
	raw = bytes.TrimSpace(bytes.TrimPrefix(bytes.TrimSpace(raw), []byte("data:")))
	if len(raw) == 0 || raw[0] != '{' {
		return
	}
	var event envelope
	if json.Unmarshal(raw, &event) != nil {
		o.unclear = true
		return
	}
	for _, got := range []string{event.Model, event.Message.Model, event.Response.Model} {
		if got != "" && !cascade.SameModel(o.model, got) {
			o.changed = true
		}
	}
	o.failed = o.failed || event.Type == "error"
	switch o.protocol {
	case Messages:
		switch event.Type {
		case "message_start":
			o.anthropic(event.Message.Usage, false)
		case "message_stop":
			o.over = o.ended
		case "message_delta", "message":
			var delta struct {
				Stop string `json:"stop_reason"`
			}
			_ = json.Unmarshal(event.Delta, &delta)
			o.ended = true
			o.cut = o.cut || event.Stop == "max_tokens" || delta.Stop == "max_tokens"
			o.anthropic(event.Usage, true)
		}
	case Responses:
		switch {
		case event.Type == "response.completed" || event.Type == "response.incomplete" || event.Type == "response.failed":
			o.ended, o.over = true, true
			o.stopped(strings.TrimPrefix(event.Type, "response."), event.Response.Cut.Reason)
			o.openAI(event.Response.Usage, event.Response.Tier)
		case event.Object == "response":
			o.ended = true
			o.stopped(event.Status, event.Cut.Reason)
			o.openAI(event.Usage, event.Tier)
		}
	}
}

// A failed, cancelled or pending response is not a final receipt.
func (o *observer) stopped(status, why string) {
	switch {
	case status == "", status == "completed":
	case status == "incomplete" && why == "max_output_tokens":
		o.cut = true
	default:
		o.failed = true
	}
}

// counts reads a usage object by its known keys. Anything else that is not
// zero or empty could be a charge, so it makes the answer unclear.
type counts struct {
	fields object
	clear  bool
}

func (o *observer) open(raw json.RawMessage) *counts {
	c := &counts{clear: true}
	if json.Unmarshal(raw, &c.fields) != nil {
		c.clear = false
	}
	return c
}

func (c *counts) take(key string) json.RawMessage {
	raw := c.fields[key]
	delete(c.fields, key)
	return raw
}

func (c *counts) number(key string) (n int64, known bool) {
	raw := c.take(key)
	if empty(raw) {
		return 0, false
	}
	if json.Unmarshal(raw, &n) != nil || n < 0 {
		c.clear = false
	}
	return n, true
}

// one allows only these values of a text.
func (c *counts) one(key string, allowed ...string) {
	raw := c.take(key)
	if nothing(raw) {
		return
	}
	for _, value := range allowed {
		if text(raw) == value {
			return
		}
	}
	c.clear = false
}

func (c *counts) done() bool {
	for _, raw := range c.fields {
		if !nothing(raw) {
			return false
		}
	}
	return c.clear
}

func nothing(raw json.RawMessage) bool {
	switch string(raw) {
	case "", "null", "0", "false", `""`, "[]", "{}":
		return true
	}
	var fields object
	if json.Unmarshal(raw, &fields) != nil {
		return false
	}
	for _, value := range fields {
		if !nothing(value) {
			return false
		}
	}
	return true
}

func (o *observer) anthropic(raw json.RawMessage, last bool) {
	if empty(raw) {
		return
	}
	c := o.open(raw)
	input, hasInput := c.number("input_tokens")
	output, hasOutput := c.number("output_tokens")
	written, _ := c.number("cache_creation_input_tokens")
	read, _ := c.number("cache_read_input_tokens")
	kept := o.open(c.take("cache_creation"))
	short, _ := kept.number("ephemeral_5m_input_tokens")
	long, _ := kept.number("ephemeral_1h_input_tokens")
	c.one("service_tier", "standard")
	c.one("speed", "standard")
	c.one("inference_geo", "global", "not_available")
	c.take("output_tokens_details") // part of output_tokens
	// One iteration is the call itself. More are calls the counts leave out.
	var iterations []struct {
		Type string `json:"type"`
	}
	if rounds := c.take("iterations"); !empty(rounds) && json.Unmarshal(rounds, &iterations) != nil {
		c.clear = false
	}
	for _, iteration := range iterations {
		c.clear = c.clear && iteration.Type == "message"
	}
	if len(kept.fields) > 0 && !kept.done() || !c.done() || short+long > written {
		o.unclear = true
		return
	}
	// A delta repeats totals, so the largest value seen is the total.
	written = max(o.seen.cacheWrite+o.seen.cacheWriteShort, written)
	o.seen.input = max(o.seen.input, input)
	o.seen.cacheWriteShort = max(o.seen.cacheWriteShort, short)
	o.seen.cacheWrite = written - o.seen.cacheWriteShort
	o.seen.cacheRead = max(o.seen.cacheRead, read)
	o.seen.output = max(o.seen.output, output)
	o.hasInput = o.hasInput || hasInput
	o.final = o.final || last && hasOutput && o.hasInput
}

func (o *observer) openAI(raw json.RawMessage, tier string) {
	if empty(raw) {
		return
	}
	c := o.open(raw)
	input, hasInput := c.number("input_tokens")
	output, hasOutput := c.number("output_tokens")
	c.take("total_tokens")
	c.take("output_tokens_details") // part of output_tokens
	var cached, written int64
	if raw := c.take("input_tokens_details"); !empty(raw) {
		details := o.open(raw)
		cached, _ = details.number("cached_tokens")
		written, _ = details.number("cache_write_tokens")
		if raw := details.take("cache_write_tokens_details"); !empty(raw) {
			// The 12-hour write costs more, and is never asked for.
			kinds := o.open(raw)
			kinds.number("ttl_30m_tokens")
			c.clear = c.clear && kinds.done()
		}
		c.clear = c.clear && details.done()
	}
	if !hasInput || !hasOutput || !c.done() || cached+written > input || (tier != "" && tier != "default") {
		o.unclear = true
		return
	}
	o.seen = usage{input: input - cached - written, cacheWrite: written, cacheRead: cached, output: output}
	o.final = true
}
