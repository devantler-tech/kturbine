package meter

import (
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"
)

var (
	claude = Lane{Protocol: Messages, Model: "m", MaxOutput: 1000}
	codex  = Lane{Protocol: Responses, Model: "m", MaxOutput: 1000}
)

func TestWhatTheHarnessesReallySendIsAdmitted(t *testing.T) {
	for file, lane := range map[string]Lane{
		"testdata/claude-code-2.1.355.json": {Protocol: Messages, Model: "claude-opus-5-6", MaxOutput: 1000},
		"testdata/codex-0.180.0.json":       {Protocol: Responses, Model: "gpt-6-luna", MaxOutput: 1000},
	} {
		t.Run(file, func(t *testing.T) {
			raw, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			got, err := lane.admit(raw)
			out, limit := got.body, got.output
			if err != nil {
				t.Fatal(err)
			}
			if limit != 1000 || strings.Contains(string(out), "metadata") {
				t.Fatalf("limit %d, forwarded %s", limit, out)
			}
		})
	}
}

func TestOrdinaryWorkIsAdmitted(t *testing.T) {
	for name, tc := range map[string]struct {
		lane   Lane
		body   string
		images int64
	}{
		"tool round":  {claude, `{"model":"m","messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"","signature":"s"},{"type":"tool_use","id":"1","name":"Read","input":{"type":"document"}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"1","content":[{"type":"text","text":"x"},{"type":"image","source":{"type":"base64","data":""}}]}]}]}`, 10000},
		"codex round": {codex, `{"model":"m","input":[{"type":"reasoning","encrypted_content":"e"},{"type":"custom_tool_call","name":"exec","input":"ls"},{"type":"custom_tool_call_output","output":[{"type":"input_text","text":"x"},{"type":"input_image","image_url":"data:image/png;base64,"}]},{"role":"user","content":"go on"}]}`, 36000},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := tc.lane.admit([]byte(tc.body))
			out, input := got.body, got.input
			if err != nil {
				t.Fatal(err)
			}
			if want := int64(len(out)) + 2000 + tc.images; input != want {
				t.Fatalf("reserved for %d tokens, want %d", input, want)
			}
		})
	}
}

func TestTheProvidersOwnPriceSettingIsNeverUsed(t *testing.T) {
	for body, lane := range map[string]Lane{
		`{"model":"m","messages":[],"service_tier":"auto","inference_geo":"us"}`: claude,
		`{"model":"m","input":"x"}`:                                        codex,
		`{"model":"m","input":"x","service_tier":"priority","store":true}`: codex,
	} {
		admitted, err := lane.admit([]byte(body))
		out := admitted.body
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			Tier  string `json:"service_tier"`
			Geo   string `json:"inference_geo"`
			Store bool   `json:"store"`
		}
		_ = json.Unmarshal(out, &got)
		if (got.Tier != "standard_only" && got.Tier != "default") || got.Store || (got.Geo == "global") != (lane.Protocol == Messages) {
			t.Fatalf("forwarded %s", out)
		}
	}
}

func TestCostsTheMeterCannotSeeAreRefused(t *testing.T) {
	message := func(block string) string {
		return `{"model":"m","messages":[{"role":"user","content":[` + block + `]}]}`
	}
	for _, body := range []string{
		`[]`, `null`, `{"model":"m","messages":[]} {}`, `{"model":"m","messages":[]`,
		`{"model":"dearer","messages":[]}`,
		`{"model":"m","messages":"x"}`,
		`{"model":"m","messages":[],"max_tokens":-1}`,
		`{"model":"m","Model":"dearer","messages":[]}`,
		`{"model":"m","messages":[],"messages":[{"role":"user","content":[{"type":"document"}]}]}`,
		`{"model":"m","messages":[],"speed":"fast"}`,
		`{"model":"m","messages":[],"compaction":{}}`,
		`{"model":"m","messages":[],"container":"c"}`,
		`{"model":"m","messages":[],"mcp_servers":[]}`,
		`{"model":"m","messages":[],"context_management":{"edits":[{"type":"compact_20260112"}]}}`,
		`{"model":"m","messages":[],"context_management":{"edits":[],"other":1}}`,
		`{"model":"m","messages":[],"tools":[{"type":"web_search_20260209","name":"web_search"}]}`,
		`{"model":"m","messages":[],"tools":[{"type":"web_search_20260209","type":"custom"}]}`,
		`{"model":"m","messages":[],"tools":[{"type":"custom","Type":"web_search_20260209"}]}`,
		`{"model":"m","messages":[],"tools":[{"Type":"web_search_20260209"}]}`,
		`{"model":"m","messages":[],"tools":[{"type":null}]}`,
		`{"model":"m","messages":[],"system":[{"type":"document"}]}`,
		message(`{"type":"document","source":{"type":"url","url":"https://x/600-pages.pdf"}}`),
		message(`{"type":"document","source":{"type":"base64","data":""}}`),
		message(`{"type":"image","source":{"type":"url","url":"https://x/a.png"}}`),
		message(`{"type":"image","source":{"type":"file","file_id":"f"}}`),
		message(`{"type":"tool_result","content":[{"type":"document"}]}`),
		message(`{"type":"unknown"}`),
	} {
		if _, err := claude.admit([]byte(body)); err == nil {
			t.Errorf("admitted %s", body)
		}
	}
	for _, body := range []string{
		`{"model":"m"}`,
		`{"model":"m","input":"x","previous_response_id":"r"}`,
		`{"model":"m","input":"x","conversation":"c"}`,
		`{"model":"m","input":"x","prompt":{"id":"p"}}`,
		`{"model":"m","input":"x","background":true}`,
		`{"model":"m","input":"x","prompt_cache_retention":"24h"}`,
		`{"model":"m","input":"x","instructions":[{"type":"item_reference"}]}`,
		`{"model":"m","input":"x","tools":[{"type":"web_search"}]}`,
		`{"model":"m","input":"x","tools":[{"type":"mcp","server_url":"https://x"}]}`,
		`{"model":"m","input":[{"type":"additional_tools","tools":[{"type":"web_search"}]}]}`,
		`{"model":"m","input":[{"type":"additional_tools","tools":[{"type":"namespace","name":"n","tools":[{"type":"code_interpreter"}]}]}]}`,
		`{"model":"m","input":[{"type":"item_reference","id":"i"}]}`,
		`{"model":"m","input":[{"type":"reasoning","id":"i"}]}`,
		`{"model":"m","input":[{"type":"message","id":"i"}]}`,
		`{"model":"m","input":[{"role":"user","content":[{"type":"input_file","file_url":"https://x"}]}]}`,
		`{"model":"m","input":[{"role":"user","content":[{"type":"input_image","image_url":"https://x/a.png"}]}]}`,
		`{"model":"m","input":[{"role":"user","content":[{"type":"input_image","file_id":"f","image_url":"data:image/png;base64,"}]}]}`,
		`{"model":"m","input":[{"type":"function_call_output","output":[{"type":"input_file","file_id":"f"}]}]}`,
	} {
		if _, err := codex.admit([]byte(body)); err == nil {
			t.Errorf("admitted %s", body)
		}
	}
}

// One unknown key at any depth is enough to refuse. The first is a cache write
// that costs twice what the meter would record.
func TestAnUnknownKeyIsRefusedAtEveryDepth(t *testing.T) {
	const cached = `"prompt_cache_breakpoint":{"mode":"explicit","ttl":"12h"}`
	bodies := map[string]Lane{
		`{"model":"m","input":[{"role":"user","content":[{"type":"input_text","text":"x",` + cached + `}]}]}`:                            codex,
		`{"model":"m","input":[{"type":"function_call_output","output":[{"type":"input_text","text":"x",` + cached + `}]}]}`:             codex,
		`{"model":"m","input":[{"role":"user","content":[{"type":"input_text","text":{"x":1}}]}]}`:                                       codex,
		`{"model":"m","input":[{"type":"compaction_trigger"}]}`:                                                                          codex,
		`{"model":"m","input":"x","include":["web_search_call.results"]}`:                                                                codex,
		`{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"x","cache_control":{"type":"ephemeral","new":1}}]}]}`: claude,
		`{"model":"m","messages":[{"role":"user","content":[{"type":"tool_result","content":[{"type":"text","text":"x","new":1}]}]}]}`:   claude,
		`{"model":"m","messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","data":"","new":1}}]}]}`:           claude,
	}
	for _, file := range []string{"testdata/claude-code-2.1.355.json", "testdata/codex-0.180.0.json"} {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		lane := Lane{Protocol: Messages, Model: "claude-opus-5-6", MaxOutput: 1000}
		if strings.Contains(file, "codex") {
			lane = Lane{Protocol: Responses, Model: "gpt-6-luna", MaxOutput: 1000}
		}
		var whole any
		if err := json.Unmarshal(raw, &whole); err != nil {
			t.Fatal(err)
		}
		// These hold what a tool wants or got, which has no price of its own.
		free := map[string]bool{"input_schema": true, "parameters": true, "format": true, "input": true, "summary": true, "metadata": true, "client_metadata": true}
		seen := 0
		var visit func(value any, path string)
		visit = func(value any, path string) {
			switch v := value.(type) {
			case []any:
				for i, one := range v {
					visit(one, path+"["+strconv.Itoa(i)+"]")
				}
			case map[string]any:
				for key, one := range v {
					_, list := one.([]any)
					if !free[key] || key == "input" && list {
						visit(one, path+"."+key)
					}
				}
				v["new_priced_thing"] = 1
				seen++
				body, _ := json.Marshal(whole)
				if _, err := lane.admit(body); err == nil {
					t.Errorf("%s: an unknown key at %s was admitted", file, path)
				}
				delete(v, "new_priced_thing")
			}
		}
		visit(whole, "")
		if seen < 20 {
			t.Fatalf("%s: only %d places tried", file, seen)
		}
	}
	for body, lane := range bodies {
		if _, err := lane.admit([]byte(body)); err == nil {
			t.Errorf("admitted %s", body)
		}
	}
}

func TestCodeIsNotCountedAsLongerThanItIs(t *testing.T) {
	got, err := codex.admit([]byte(`{"model":"m","input":"a <b> && c"}`))
	out := got.body
	if err != nil || !strings.Contains(string(out), "a <b> && c") {
		t.Fatalf("forwarded %s, %v", out, err)
	}
}

func TestAReferenceCountsAsTheWholeTool(t *testing.T) {
	body := func(name string, times int) []byte {
		refs := strings.TrimSuffix(strings.Repeat(`{"type":"tool_reference","tool_name":"`+name+`"},`, times), ",")
		return []byte(`{"model":"m","tools":[{"name":"big","description":"` + strings.Repeat("x", 21000) + `","input_schema":{},"defer_loading":true}],` +
			`"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"1","content":[` + refs + `]}]}]}`)
	}
	got, err := claude.admit(body("big", 40))
	if err != nil || got.input < 41*21000 {
		t.Fatalf("reserved for %d tokens, %v", got.input, err)
	}
	if _, err := claude.admit(body("unknown", 1)); err == nil {
		t.Fatal("a tool of unknown size was admitted")
	}
}

func TestOnlyTheSameKeyTwiceIsRefused(t *testing.T) {
	if _, err := claude.admit([]byte(`{"model":"m","messages":[],"tools":[{"name":"t","input_schema":{"properties":{"id":{},"ID":{}}}}]}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := claude.admit([]byte(`{"model":"m","messages":[],"tools":[{"name":"t","input_schema":{"a":1,"a":2}}]}`)); err == nil {
		t.Fatal("admitted")
	}
}
