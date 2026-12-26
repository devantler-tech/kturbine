package meter

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Only what is listed here is forwarded. A key, content block or tool that is
// not known could cost money the meter does not see, so it is refused. The
// lists hold what the harnesses send (testdata) and nothing dearer.

type object = map[string]json.RawMessage

// shape lists the keys an object may have, each with a check of its value. A
// nil check allows any value, because the key cannot change the price.
type shape map[string]func(json.RawMessage) error

const (
	// The provider adds instructions for tool use that are not in the request.
	hiddenTokens = 2000
	// The most either provider counts for one image. OpenAI: 30,000 patches of
	// 1.2 tokens at the detail "original", which "auto" can mean.
	messagesImage, responsesImage = 10000, 36000
)

func (s shape) read(name string, raw json.RawMessage) (object, error) {
	var fields object
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return nil, fmt.Errorf("%s is not a JSON object", name)
	}
	for key, value := range fields {
		check, known := s[key]
		if !known {
			return nil, fmt.Errorf("the key %q in %s is not allowed", key, name)
		}
		if check != nil && !empty(value) {
			if err := check(value); err != nil {
				return nil, err
			}
		}
	}
	return fields, nil
}

func (s shape) check(name string) func(json.RawMessage) error {
	return func(raw json.RawMessage) error {
		_, err := s.read(name, raw)
		return err
	}
}

// orText allows a plain text in place of what check reads.
func orText(check func(json.RawMessage) error) func(json.RawMessage) error {
	return func(raw json.RawMessage) error {
		if raw[0] == '"' {
			return nil
		}
		return check(raw)
	}
}

func list(name string, check func(json.RawMessage) error) func(json.RawMessage) error {
	return func(raw json.RawMessage) error {
		var entries []json.RawMessage
		if json.Unmarshal(raw, &entries) != nil {
			return fmt.Errorf("%s is not a list", name)
		}
		for _, entry := range entries {
			if err := check(entry); err != nil {
				return err
			}
		}
		return nil
	}
}

func onlyText(raw json.RawMessage) error {
	if raw[0] != '"' {
		return errors.New("only text is allowed here")
	}
	return nil
}

// kinds checks an object by its type. Other is used when it has no type.
func kinds(name string, known map[string]shape, other shape) func(json.RawMessage) error {
	return func(raw json.RawMessage) error {
		var fields object
		if json.Unmarshal(raw, &fields) != nil {
			return fmt.Errorf("%s is not valid", name)
		}
		keys, exists := known[text(fields["type"])]
		if _, set := fields["type"]; !set {
			keys, exists = other, other != nil
		}
		if !exists {
			return fmt.Errorf("%s of type %q is not allowed", name, text(fields["type"]))
		}
		return keys.check(name)(raw)
	}
}

var (
	cacheControl = shape{"type": nil, "ttl": nil}.check("cache_control")
	outputConfig = shape{"effort": nil, "format": nil}.check("output_config")

	// Tools the agent runs itself. One the provider runs has its own charge.
	toolShape = shape{
		"type": nil, "name": nil, "description": nil, "input_schema": nil, "parameters": nil,
		"strict": nil, "format": nil, "defer_loading": nil, "cache_control": cacheControl,
	}
	tools = list("tools", kinds("a tool", map[string]shape{
		"function": toolShape, "custom": toolShape,
		"namespace": {
			"type": nil, "name": nil, "description": nil,
			"tools": list("tools", kinds("a tool", map[string]shape{"function": toolShape, "custom": toolShape}, nil)),
		},
	}, toolShape))
	toolChoice = orText(shape{"type": nil, "name": nil, "disable_parallel_tool_use": nil}.check("tool_choice"))

	textBlock = shape{"type": nil, "text": onlyText, "cache_control": cacheControl}
	image     = shape{"type": nil, "cache_control": cacheControl, "source": kinds("an image source", map[string]shape{
		"base64": {"type": nil, "media_type": nil, "data": onlyText},
	}, nil)}
	systemBlocks = orText(list("system", kinds("system", map[string]shape{"text": textBlock}, nil)))
	resultBlocks = orText(list("content", kinds("content", map[string]shape{
		"text": textBlock, "image": image, "tool_reference": {"type": nil, "tool_name": onlyText},
	}, nil)))
	messageBlocks = orText(list("content", kinds("content", map[string]shape{
		"text": textBlock, "image": image,
		"thinking":          {"type": nil, "thinking": onlyText, "signature": onlyText},
		"redacted_thinking": {"type": nil, "data": onlyText},
		"tool_use":          {"type": nil, "id": nil, "name": nil, "input": nil, "cache_control": cacheControl},
		"tool_result": {
			"type": nil, "tool_use_id": nil, "is_error": nil, "content": resultBlocks, "cache_control": cacheControl,
		},
	}, nil)))

	inputBlocks = orText(list("content", kinds("content", map[string]shape{
		"input_text":  {"type": nil, "text": onlyText},
		"output_text": {"type": nil, "text": onlyText, "annotations": nil, "logprobs": nil},
		"refusal":     {"type": nil, "refusal": onlyText},
		"input_image": {"type": nil, "detail": nil, "image_url": func(raw json.RawMessage) error {
			if !strings.HasPrefix(text(raw), "data:image/") {
				return errors.New("an image must be part of the request")
			}
			return nil
		}},
		// What one Codex agent tells another, readable only by the provider.
		"encrypted_content": {"type": nil, "encrypted_content": onlyText},
	}, nil)))
	inputMessage = shape{"type": nil, "id": nil, "role": nil, "status": nil, "phase": nil, "content": inputBlocks}
	inputItems   = list("the input", kinds("an input item", map[string]shape{
		"message":                 inputMessage,
		"additional_tools":        {"type": nil, "id": nil, "role": nil, "tools": tools},
		"reasoning":               {"type": nil, "id": nil, "status": nil, "summary": nil, "content": nil, "encrypted_content": onlyText},
		"function_call":           {"type": nil, "id": nil, "status": nil, "call_id": nil, "name": nil, "namespace": nil, "arguments": onlyText},
		"function_call_output":    {"type": nil, "id": nil, "status": nil, "call_id": nil, "output": inputBlocks},
		"custom_tool_call":        {"type": nil, "id": nil, "status": nil, "call_id": nil, "name": nil, "namespace": nil, "input": onlyText},
		"custom_tool_call_output": {"type": nil, "id": nil, "status": nil, "call_id": nil, "output": inputBlocks},
		"agent_message":           {"type": nil, "id": nil, "author": nil, "recipient": nil, "content": inputBlocks},
	}, inputMessage))

	requests = map[Protocol]shape{
		Messages: {
			"model": nil, "max_tokens": nil, "stop_sequences": nil, "stream": nil, "temperature": nil,
			"top_k": nil, "top_p": nil, "metadata": nil, "service_tier": nil, "inference_geo": nil,
			"system": systemBlocks, "tools": tools, "tool_choice": toolChoice, "cache_control": cacheControl,
			"output_config": outputConfig,
			"thinking":      shape{"type": nil, "budget_tokens": nil, "display": nil}.check("thinking"),
			"messages": list("messages", shape{
				"role": nil, "content": messageBlocks, "output_config": outputConfig,
			}.check("a message")),
			// Dropping old context is free. A summary is another model call, which
			// the usage reports separately.
			"context_management": shape{"edits": list("edits", kinds("a context edit", map[string]shape{
				"clear_thinking_20251015": {"type": nil, "keep": nil},
				"clear_tool_uses_20250919": {
					"type": nil, "keep": nil, "trigger": nil, "clear_at_least": nil, "exclude_tools": nil, "clear_tool_inputs": nil,
				},
			}, nil))}.check("context_management"),
		},
		Responses: {
			"model": nil, "max_output_tokens": nil, "stream": nil, "temperature": nil, "top_p": nil,
			"parallel_tool_calls": nil, "prompt_cache_key": nil, "truncation": nil, "store": nil,
			"service_tier": nil, "metadata": nil, "client_metadata": nil, "instructions": onlyText,
			"input": orText(inputItems), "tools": tools, "tool_choice": toolChoice,
			"stream_options": shape{"include_obfuscation": nil}.check("stream_options"),
			"reasoning":      shape{"effort": nil, "summary": nil, "context": nil}.check("reasoning"),
			"text":           shape{"verbosity": nil, "format": nil}.check("text"),
			"include": list("include", func(raw json.RawMessage) error {
				if text(raw) != "reasoning.encrypted_content" {
					return errors.New("include is not allowed")
				}
				return nil
			}),
		},
	}
)

// admitted is a request that may be forwarded.
type admitted struct {
	body          []byte
	input, output int64 // the most tokens it can have
	// lowered says that the agent may expect a longer answer than it can get.
	lowered bool
	// key is the same for every call of one conversation.
	key [sha256.Size]byte
}

func (l Lane) admit(body []byte) (admitted, error) {
	fail := func(err error) (admitted, error) { return admitted{}, err }
	if err := uniqueKeys(body); err != nil {
		return fail(err)
	}
	fields, err := requests[l.Protocol].read("the request", body)
	if err != nil {
		return fail(err)
	}
	if text(fields["model"]) != l.Model {
		return fail(fmt.Errorf("this lane only runs %s", l.Model))
	}
	hidden, err := l.complete(fields)
	if err != nil {
		return fail(err)
	}
	a := admitted{lowered: true, key: conversation(fields)}

	limitKey := "max_tokens"
	if l.Protocol == Responses {
		limitKey = "max_output_tokens"
	}
	limit := l.MaxOutput
	if raw := fields[limitKey]; !empty(raw) {
		var asked int64
		if json.Unmarshal(raw, &asked) != nil || asked <= 0 {
			return fail(fmt.Errorf("%s is not valid", limitKey))
		}
		limit, a.lowered = min(asked, l.MaxOutput), asked > l.MaxOutput
	}
	fields[limitKey] = json.RawMessage(fmt.Sprint(limit))
	// Without these the provider's own project setting would decide the price.
	if l.Protocol == Messages {
		fields["service_tier"] = json.RawMessage(`"standard_only"`)
		fields["inference_geo"] = json.RawMessage(`"global"`)
	} else {
		fields["service_tier"] = json.RawMessage(`"default"`)
		fields["store"] = json.RawMessage("false")
	}
	// The harness puts machine and session names in these. The model needs none.
	delete(fields, "metadata")
	delete(fields, "client_metadata")
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false) // it would make code look six times as long
	err = encoder.Encode(fields)
	// A token of text is at least one byte.
	a.body = bytes.TrimSpace(out.Bytes())
	a.input, a.output = int64(len(a.body))+hiddenTokens+hidden, limit
	return a, err
}

// conversation names the agent that asks. Codex says which thread it is. For
// Claude Code it is the system text and the first message, without the cache
// marks that move from call to call. Both stay when a request is tried again with
// more in it. After Claude Code has summarised its past, it is a new conversation.
func conversation(fields object) [sha256.Size]byte {
	var codex struct {
		Thread string `json:"thread_id"`
	}
	if _ = json.Unmarshal(fields["client_metadata"], &codex); codex.Thread != "" {
		return sha256.Sum256([]byte(codex.Thread))
	}
	texts := func(raw json.RawMessage) string {
		var blocks []object
		if json.Unmarshal(raw, &blocks) != nil {
			return text(raw)
		}
		all := ""
		for _, block := range blocks {
			all += text(block["text"])
		}
		return all
	}
	var first []object
	if json.Unmarshal(append(fields["messages"], fields["input"]...), &first) != nil || len(first) == 0 {
		first = []object{{"content": fields["input"]}}
	}
	name, _ := json.Marshal([]string{texts(fields["system"]), text(fields["instructions"]), texts(first[0]["content"])})
	return sha256.Sum256(name)
}

// complete refuses parts that only point at something the provider stored, and
// returns the most tokens that images and references add to the text.
func (l Lane) complete(fields object) (int64, error) {
	key, kind, each := "messages", "image", int64(messagesImage)
	if l.Protocol == Responses {
		key, kind, each = "input", "input_image", responsesImage
	}
	if empty(fields[key]) {
		return 0, fmt.Errorf("%s is missing", key)
	}
	// The provider writes out the whole tool wherever a reference names it.
	var defined []object
	_ = json.Unmarshal(fields["tools"], &defined)
	tools := map[string]int64{}
	for _, tool := range defined {
		raw, _ := json.Marshal(tool)
		tools[text(tool["name"])] = int64(len(raw))
	}
	var tokens int64
	var unknown error
	var walk func(raw json.RawMessage)
	walk = func(raw json.RawMessage) {
		var parts []object
		if json.Unmarshal(raw, &parts) != nil {
			return // a text
		}
		for _, part := range parts {
			switch text(part["type"]) {
			case kind:
				tokens += each
			case "tool_reference":
				size, exists := tools[text(part["tool_name"])]
				if !exists {
					unknown = fmt.Errorf("the request refers to the tool %q, which it does not have", text(part["tool_name"]))
				}
				tokens += size
			}
			walk(part["content"])
			walk(part["output"])
		}
	}
	walk(fields[key])
	if unknown != nil {
		return 0, unknown
	}
	var items []object
	if json.Unmarshal(fields[key], &items) != nil {
		return tokens, nil
	}
	for _, item := range items {
		switch text(item["type"]) {
		case "", "message":
			if empty(item["role"]) || empty(item["content"]) {
				return 0, errors.New("a message needs a role and its content")
			}
		case "reasoning":
			if text(item["encrypted_content"]) == "" {
				return 0, errors.New("reasoning the provider stored is not allowed")
			}
		}
	}
	return tokens, nil
}

func empty(raw json.RawMessage) bool { return len(raw) == 0 || string(raw) == "null" }

func text(raw json.RawMessage) (s string) {
	_ = json.Unmarshal(raw, &s)
	return s
}

// uniqueKeys refuses an object with the same key twice. Which one counts would be
// the provider's choice, not the one that was checked.
func uniqueKeys(body []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	type level struct {
		keys map[string]bool // nil in a list
		key  bool            // a key comes next
	}
	var stack []level
	for {
		token, err := decoder.Token()
		if err != nil {
			return errors.New("the request is not valid JSON")
		}
		top := len(stack) - 1
		if name, isText := token.(string); isText && top >= 0 && stack[top].key {
			if stack[top].keys[name] {
				return fmt.Errorf("the key %q appears twice", name)
			}
			stack[top].keys[name], stack[top].key = true, false
			continue
		}
		switch token {
		case json.Delim('{'):
			stack = append(stack, level{keys: map[string]bool{}, key: true})
			continue
		case json.Delim('['):
			stack = append(stack, level{})
			continue
		case json.Delim('}'), json.Delim(']'):
			stack = stack[:top]
		}
		if len(stack) == 0 {
			if decoder.More() {
				return errors.New("the request is more than one JSON value")
			}
			return nil
		}
		stack[len(stack)-1].key = stack[len(stack)-1].keys != nil
	}
}
