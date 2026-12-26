package mcp

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestActiveUsersPayloadOrdersUsersByUID(t *testing.T) {
	tests := []struct {
		name string
		uids []int
		want []int
	}{
		{name: "none", uids: nil, want: []int{}},
		{name: "already ordered", uids: []int{1000, 1001}, want: []int{1000, 1001}},
		{name: "unordered", uids: []int{5000, 1000, 1002, 1001}, want: []int{1000, 1001, 1002, 5000}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input := slices.Clone(tt.uids)
			payload := newActiveUsersPayload("host", "role", input, nil)
			got := make([]int, 0, len(payload.Users))
			for _, user := range payload.Users {
				got = append(got, user.UID)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("UIDs = %v, want %v", got, tt.want)
			}
			if !slices.Equal(input, tt.uids) {
				t.Errorf("input mutated to %v, want %v", input, tt.uids)
			}
		})
	}
}

// userOrderAttempts makes a random order visible: a two-entry map is reversed
// in roughly one iteration in eight.
const userOrderAttempts = 100

// The server holds a concrete collector, so these handlers are exercised against
// the users of the test host. Map iteration is randomized on every range, hence
// the repeated calls.
func TestPerUserListingsAreOrderedByUID(t *testing.T) {
	server := newStatusProtocolTestServer(t)
	samples := server.metricsCollector.GetAllUserMetrics()
	if len(samples) < 2 {
		t.Skip("ordering needs at least two observed users")
	}
	uids := slices.Sorted(maps.Keys(samples))
	rows := make([]string, 0, len(uids))
	for _, uid := range uids {
		rows = append(rows, samples[uid].Username)
	}

	toolText := func(t *testing.T, name string) string {
		t.Helper()
		result := callStatusOverHTTP(t, server, "tools/call", name, map[string]any{
			"name": name, "arguments": map[string]any{},
		})
		report, ok := result["report"].(string)
		if !ok {
			t.Fatalf("%s report = %T, want string", name, result["report"])
		}
		return report
	}

	tests := []struct {
		name  string
		text  func(*testing.T) string
		entry func(username string) string
	}{
		{
			name:  "get_cpu_report",
			text:  func(t *testing.T) string { return toolText(t, "get_cpu_report") },
			entry: func(username string) string { return "\n" + username + "\n    CPU usage:" },
		},
		{
			name:  "get_mem_report",
			text:  func(t *testing.T) string { return toolText(t, "get_mem_report") },
			entry: func(username string) string { return "\n" + username + "\n    Memory:" },
		},
		{
			name: "user-analysis",
			text: func(t *testing.T) string {
				return callPromptOverHTTP(t, server, "user-analysis")
			},
			entry: func(username string) string { return " | " + username + " | " },
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for range userOrderAttempts {
				text := tt.text(t)
				previous := -1
				for _, username := range rows {
					position := strings.Index(text, tt.entry(username))
					if position <= previous {
						t.Fatalf("user %q missing or out of UID order %v:\n%s", username, uids, text)
					}
					previous = position
				}
			}
		})
	}

	t.Run("get_user_metrics", func(t *testing.T) {
		for range userOrderAttempts {
			_, result, err := server.handleGetUserMetrics(context.Background(), &mcp.CallToolRequest{}, GetUserMetricsArgs{})
			if err != nil {
				t.Fatalf("handleGetUserMetrics() error = %v", err)
			}
			got := make([]int, 0, len(result.Users))
			for _, user := range result.Users {
				got = append(got, user.UID)
			}
			if !slices.IsSorted(got) {
				t.Fatalf("UIDs = %v, want ascending order", got)
			}
		}
	})
}
