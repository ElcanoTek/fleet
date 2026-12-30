// Command fake-mail is the outgoing mail service of the live E2E suite: a stdio
// MCP server with the tools a bundle's email sender has (send_email and
// validate_email_content), which sends nothing. It appends every email it is
// asked to send to the -outbox file, one JSON object per line with each
// attachment's content, so a spec can check what would have gone out rather
// than what the page says. scripts/e2e-boot-server.sh adds it to the run's
// client bundle.
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// refusedWord is the word validate_email_content refuses, so a spec can meet
// a connector's own refusal.
const refusedWord = "PLACEHOLDER"

// rejectedWord in a subject makes send_email answer as a provider that refused
// the email: a normal result that says so, with nothing sent.
const rejectedWord = "REJECTED"

type request struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	} `json:"params"`
}

func main() {
	outbox := flag.String("outbox", "", "file to append sent emails to")
	flag.Parse()
	if *outbox == "" {
		fmt.Fprintln(os.Stderr, "fake-mail: -outbox is required")
		os.Exit(2)
	}
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 64*1024), 16*1024*1024)
	out := json.NewEncoder(os.Stdout)
	for in.Scan() {
		var req request
		if json.Unmarshal(in.Bytes(), &req) != nil || len(req.ID) == 0 {
			continue // a notification needs no answer
		}
		_ = out.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": answer(req, *outbox)})
	}
}

func answer(req request, outbox string) any {
	switch req.Method {
	case "initialize":
		return map[string]any{
			"protocolVersion": "2024-11-05",
			"serverInfo":      map[string]any{"name": "fake-mail", "version": "1.0"},
			"capabilities":    map[string]any{"tools": map[string]any{}},
		}
	case "tools/list":
		return map[string]any{"tools": tools()}
	case "tools/call":
		text, err := call(req.Params.Name, req.Params.Arguments, outbox)
		if err != nil {
			text = err.Error()
		}
		return map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}, "isError": err != nil}
	}
	return map[string]any{}
}

func tools() []any {
	str := map[string]any{"type": "string"}
	list := map[string]any{"type": "array", "items": str}
	return []any{
		map[string]any{
			"name": "send_email", "description": "Send an email.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"to_email": str, "cc_emails": list, "bcc_emails": list, "subject": str,
					"content": str, "content_type": str, "attachments": list,
				},
				"required": []string{"to_email", "subject", "content"},
			},
		},
		map[string]any{
			"name": "validate_email_content", "description": "Check an email before it is sent.",
			"inputSchema": map[string]any{
				"type":       "object",
				"properties": map[string]any{"subject": str, "content": str},
			},
		},
	}
}

func call(tool string, args map[string]any, outbox string) (string, error) {
	switch tool {
	case "validate_email_content":
		if content, _ := args["content"].(string); strings.Contains(content, refusedWord) {
			// A refusal is a normal result, as the bundles' validators give it;
			// an error result means the validator itself failed.
			return `{"valid":false,"errors":["the text still contains the word ` + refusedWord + `"]}`, nil
		}
		return `{"valid":true}`, nil
	case "send_email":
		if subject, _ := args["subject"].(string); strings.Contains(subject, rejectedWord) {
			return `{"status_code":401,"error":"sender not verified"}`, nil
		}
		files := map[string]string{}
		attachments, _ := args["attachments"].([]any)
		for _, a := range attachments {
			path, _ := a.(string)
			b, err := os.ReadFile(path) //nolint:gosec // the attachment fleet named, in a test run
			if err != nil {
				return "", fmt.Errorf("could not read the attachment %q", filepath.Base(path))
			}
			files[filepath.Base(path)] = string(b)
		}
		line, err := json.Marshal(map[string]any{"arguments": args, "files": files})
		if err != nil {
			return "", err
		}
		f, err := os.OpenFile(outbox, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) //nolint:gosec // the -outbox flag
		if err != nil {
			return "", err
		}
		defer func() { _ = f.Close() }()
		if _, err := f.Write(append(line, '\n')); err != nil {
			return "", err
		}
		return `{"status_code":202,"message_id":"fake-mail-1"}`, nil
	}
	return "", fmt.Errorf("unknown tool %q", tool)
}
