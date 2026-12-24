package agentcore

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
)

// Estimate in quarter tokens. Count digits and separators individually:
// short numeric cells get little of the compression typical of prose.
const mcpTokenLimit = 12000

func estimatedOutputTokens(s string) int {
	units := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == ' ' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' {
			units++
		} else {
			units += 4
		}
	}
	return (units + 3) / 4
}

// Keep whole records at either end. Limit parsing as well as rendering:
// both decoders can allocate an entire record before returning control.
func tablePreview(content, format string) string {
	if len(content) > 8<<20 {
		return ""
	}
	var columns string
	var first, last [2]string
	count := 0
	add := func(row string) {
		if count < 2 {
			first[count] = row
		}
		last[0], last[1] = last[1], row
		count++
	}
	if format == "json" {
		s := strings.TrimSpace(content)
		if !strings.HasPrefix(s, "[") {
			return ""
		}
		d := json.NewDecoder(strings.NewReader(s))
		if _, err := d.Token(); err != nil {
			return ""
		}
		var row json.RawMessage
		for d.More() {
			if d.Decode(&row) != nil || len(row) == 0 || row[0] != '{' || len(row) > 16384 {
				return ""
			}
			if count == 0 {
				var obj map[string]json.RawMessage
				if json.Unmarshal(row, &obj) != nil {
					return ""
				}
				keys := make([]string, 0, len(obj))
				for k := range obj {
					keys = append(keys, k)
				}
				slices.Sort(keys)
				b, _ := json.Marshal(keys)
				columns = string(b)
			}
			add(string(row))
		}
		if _, err := d.Token(); err != nil {
			return ""
		}
		if d.Decode(&row) != io.EOF {
			return ""
		}
	} else {
		line, _, ok := strings.Cut(content, "\n")
		if !ok || len(line) > 16384 || !strings.ContainsAny(line, ",\t") {
			return ""
		}
		r := csv.NewReader(strings.NewReader(content))
		if strings.Contains(line, "\t") {
			r.Comma = '\t'
		}
		r.ReuseRecord = true
		header, err := r.Read()
		if err != nil || len(header) < 2 {
			return ""
		}
		columns = strings.TrimSpace(content[:r.InputOffset()])
		for {
			start := r.InputOffset()
			_, err := r.Read()
			if err == io.EOF {
				break
			}
			if err != nil || r.InputOffset()-start > 16384 {
				return ""
			}
			add(strings.TrimRight(content[start:r.InputOffset()], "\r\n"))
		}
	}
	if count < 4 {
		return ""
	}
	return fmt.Sprintf("rows: %d\ncolumns: %s\nfirst rows:\n%s\nlast rows:\n%s", count, columns, strings.Join(first[:], "\n"), strings.Join(last[:], "\n"))
}

func fitsTokenBudget(tool, text string) bool {
	return !strings.HasPrefix(tool, "mcp_") || estimatedOutputTokens(text) <= mcpTokenLimit
}
