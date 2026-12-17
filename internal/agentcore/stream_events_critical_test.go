package agentcore

import "testing"

type capturingObserver struct{ events []map[string]any }

func (c *capturingObserver) Observe(_ string, payload map[string]any) {
	c.events = append(c.events, payload)
}

// A tool.call frame carries the run's own critical classification, so the
// chat surface never cuts off a write a Send now would interrupt
// (docs/INPUT-QUEUE.md, "Send now interrupts").
func TestOnToolCall_StampsTheRunsCriticalClassification(t *testing.T) {
	t.Parallel()

	obs := &capturingObserver{}
	sink := newStreamSink(obs)
	sink.isCritical = func(name string) bool { return name == "mcp_custom_connector_write_floor" }

	sink.onToolCall("c1", "mcp_custom_connector_write_floor", `{}`)
	sink.onToolCall("c2", "tool_call", `{"name":"mcp_custom_connector_write_floor","arguments":{}}`)
	sink.onToolCall("c3", "mcp_custom_connector_read_report", `{}`)

	want := []bool{true, true, false}
	if len(obs.events) != len(want) {
		t.Fatalf("events = %d, want %d", len(obs.events), len(want))
	}
	for i, w := range want {
		v, has := obs.events[i]["critical"]
		if w && v != true {
			t.Fatalf("event %d critical = %v, want true", i, v)
		}
		if !w && has {
			t.Fatalf("event %d carries critical: a non-critical frame is unchanged", i)
		}
	}

	plain := &capturingObserver{}
	newStreamSink(plain).onToolCall("c4", "mcp_x_execute_plan", `{}`)
	if _, ok := plain.events[0]["critical"]; ok {
		t.Fatal("a sink with no classification stamps nothing")
	}
}
