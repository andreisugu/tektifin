package metadata

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// SendDiscordEmbed sends a compact notification to an optional Discord webhook (zero idle cost).
func SendDiscordEmbed(ctx context.Context, webhookURL, title, description string) error {
	webhookURL = strings.TrimSpace(webhookURL)
	if webhookURL == "" {
		return nil
	}
	payload, _ := json.Marshal(map[string]any{
		"username": "Tektifin",
		"embeds": []map[string]any{
			{
				"title":       title,
				"description": description,
				"color":       0x58A6FF,
				"timestamp":   time.Now().UTC().Format(time.RFC3339),
			},
		},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, webhookURL, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	c := &http.Client{Timeout: 8 * time.Second}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("discord webhook HTTP %d", resp.StatusCode)
	}
	return nil
}

// FormatAddedSummary builds a clean concise summary of newly indexed titles for Discord.
func FormatAddedSummary(added []string) string {
	if len(added) == 0 {
		return ""
	}
	maxShow := 12
	lines := make([]string, 0, maxShow+1)
	for i, t := range added {
		if i >= maxShow {
			lines = append(lines, fmt.Sprintf("...and %d more", len(added)-maxShow))
			break
		}
		lines = append(lines, "• "+t)
	}
	return strings.Join(lines, "\n")
}
