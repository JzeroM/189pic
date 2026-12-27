// Package resource implements aggregated Quark share-link discovery from
// Telegram channels, configurable websites/RSS/JSON endpoints and QQ channels.
package resource

import (
	"time"

	"github.com/JzeroM/189pic/internal/media"
	"github.com/JzeroM/189pic/internal/store"
)

const (
	TypeTelegram = "telegram"
)

// SourceView is the API-safe representation of a source. Secret config fields
// are masked by the web layer; Config holds raw JSON for internal use.
type SourceView struct {
	store.ResourceSource
	Config map[string]any `json:"config,omitempty"`
	Items  int            `json:"items"`
}

// SearchRequest is the input for aggregated resource search.
type SearchRequest struct {
	Query     string   `json:"query"`
	SourceIDs []int64  `json:"sourceIds,omitempty"`
	Types     []string `json:"types,omitempty"`
	Include   []string `json:"include,omitempty"`
	Exclude   []string `json:"exclude,omitempty"`
	Refresh   bool     `json:"refresh,omitempty"`
	Limit     int      `json:"limit,omitempty"`
}

// Item is one aggregated search result.
type Item struct {
	store.ResourceItem
	Media   *media.Info `json:"media,omitempty"`
	Sources []SourceRef `json:"sources,omitempty"`
}

// SourceRef identifies where a deduplicated result came from.
type SourceRef struct {
	SourceID   int64  `json:"sourceId"`
	SourceName string `json:"sourceName"`
	SourceType string `json:"sourceType"`
}

// SourceStat reports one source's search/sync contribution.
type SourceStat struct {
	SourceID   int64  `json:"sourceId"`
	SourceName string `json:"sourceName"`
	SourceType string `json:"sourceType"`
	Count      int    `json:"count"`
	Error      string `json:"error,omitempty"`
}

// SearchResult is returned by Service.Search.
type SearchResult struct {
	Items  []Item       `json:"items"`
	Stats  []SourceStat `json:"stats"`
	Errors []string     `json:"errors,omitempty"`
	Total  int          `json:"total"`
}

// SyncOutcome describes an indexing run for one source.
type SyncOutcome struct {
	SourceID int64  `json:"sourceId"`
	Fetched  int    `json:"fetched"`
	Inserted int    `json:"inserted"`
	Status   string `json:"status"`
	Error    string `json:"error,omitempty"`
	SyncedAt int64  `json:"syncedAt"`
}

// Result is an internal provider fetch result.
type Result struct {
	Items []store.ResourceItem
}

// FetchOptions controls provider requests.
type FetchOptions struct {
	Query string
	Limit int
	Now   time.Time
}
