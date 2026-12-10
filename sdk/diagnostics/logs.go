package diagnostics

import (
	"context"
	"sort"
	"strings"
)

type LogScanMatch struct {
	LineNumber int      `json:"line_number"`
	Line       string   `json:"line"`
	Keywords   []string `json:"keywords"`
	Before     []string `json:"before,omitempty"`
	After      []string `json:"after,omitempty"`
}

func MatchLogs(ctx context.Context, text string, keywords []string, contextLines int) ([]LogScanMatch, error) {
	lines := splitLogLines(text)
	var matches []LogScanMatch
	for i, line := range lines {
		if err := ctx.Err(); err != nil {
			return matches, err
		}
		lower := strings.ToLower(line)
		var found []string
		for _, keyword := range keywords {
			if strings.Contains(lower, keyword) {
				found = append(found, keyword)
			}
		}
		if len(found) == 0 {
			continue
		}
		match := LogScanMatch{
			LineNumber: i + 1,
			Line:       line,
			Keywords:   found,
			Before:     surroundingLines(lines, i-contextLines, i),
			After:      surroundingLines(lines, i+1, i+1+contextLines),
		}
		matches = append(matches, match)
	}
	return matches, nil
}
func splitLogLines(text string) []string {
	var lines []string
	for _, rawLine := range strings.Split(text, "\n") {
		line := strings.TrimRight(rawLine, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		lines = append(lines, line)
	}
	return lines
}
func surroundingLines(lines []string, start, end int) []string {
	if start < 0 {
		start = 0
	}
	if end > len(lines) {
		end = len(lines)
	}
	if start >= end {
		return nil
	}
	return append([]string(nil), lines[start:end]...)
}
func NormalizeKeywords(keywords []string) []string {
	seen := map[string]bool{}
	var result []string
	for _, keyword := range keywords {
		keyword = strings.ToLower(strings.TrimSpace(keyword))
		if keyword == "" || seen[keyword] {
			continue
		}
		seen[keyword] = true
		result = append(result, keyword)
	}
	sort.Strings(result)
	return result
}
