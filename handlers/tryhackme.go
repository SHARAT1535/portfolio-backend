package handlers

import (
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"portfolio-backend/data"
	"portfolio-backend/models"
)

var (
	rankRegex   = regexp.MustCompile(`(?i)Top\s+\d+%`)
	streakRegex = regexp.MustCompile(`(?i)(\d+)\s+days?`)
	scoreRegex  = regexp.MustCompile(`(?s)(?:badge|trophy|shield|award)[^>]*>.*?(\d{1,5})\s*<|>\s*(\d{1,5})\s*</span>\s*(?:<[^>]+>\s*)*Top\s+\d+%`)
)

// TryHackMeHandler serves cached TryHackMe stats synced from the live badge endpoint.
type TryHackMeHandler struct {
	badgeURL string
	client   *http.Client
	cacheTTL time.Duration

	mu        sync.RWMutex
	cached    models.TryHackMeStats
	hasCached bool
	expiresAt time.Time
}

// NewTryHackMeHandler constructs a TryHackMeHandler with a 30-minute in-memory cache.
func NewTryHackMeHandler() *TryHackMeHandler {
	badgeURL := os.Getenv("THM_BADGE_URL")
	if badgeURL == "" {
		badgeURL = data.GetTryHackMe().BadgeScriptURL
	}
	return &TryHackMeHandler{
		badgeURL: badgeURL,
		client: &http.Client{
			Timeout: 5 * time.Second,
		},
		cacheTTL: 30 * time.Minute,
	}
}

// ServeHTTP responds with TryHackMe stats as JSON.
func (h *TryHackMeHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	stats := h.getStats()
	respondJSON(w, http.StatusOK, stats)
}

func (h *TryHackMeHandler) getStats() models.TryHackMeStats {
	now := time.Now()

	h.mu.RLock()
	if h.hasCached && now.Before(h.expiresAt) {
		cached := h.cached
		h.mu.RUnlock()
		return cached
	}
	h.mu.RUnlock()

	stats := data.GetTryHackMe()
	if h.badgeURL != "" {
		if body, err := h.fetchBadge(h.badgeURL); err == nil {
			if parseBadgeResponse(body, &stats) {
				stats.LiveSynced = true
				stats.UpdatedAt = now.UTC().Format(time.RFC3339)
			}
		}
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	// If live sync failed but we have a previous live-synced cache, keep it briefly.
	if !stats.LiveSynced && h.hasCached && h.cached.LiveSynced {
		h.expiresAt = now.Add(5 * time.Minute)
		return h.cached
	}

	h.cached = stats
	h.hasCached = true
	if stats.LiveSynced {
		h.expiresAt = now.Add(h.cacheTTL)
	} else {
		h.expiresAt = now.Add(5 * time.Minute)
	}
	return stats
}

func (h *TryHackMeHandler) fetchBadge(url string) (string, error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "Portfolio-Go-Backend/1.0")

	resp, err := h.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", io.ErrUnexpectedEOF
	}

	bytes, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil {
		return "", err
	}
	return string(bytes), nil
}

// parseBadgeResponse extracts live ranking, streak, and score from TryHackMe's badge payload.
func parseBadgeResponse(body string, stats *models.TryHackMeStats) bool {
	if body == "" || stats == nil {
		return false
	}

	// Unescape common JS string escapes in case the script wraps HTML in a JS string.
	normalized := strings.ReplaceAll(body, `\"`, `"`)
	normalized = strings.ReplaceAll(normalized, `\'`, `'`)
	normalized = strings.ReplaceAll(normalized, `\n`, " ")

	updated := false

	if match := rankRegex.FindString(normalized); match != "" {
		stats.Ranking = normalizeRank(match)
		updated = true
	}

	if matches := streakRegex.FindStringSubmatch(normalized); len(matches) == 2 {
		if days, err := strconv.Atoi(matches[1]); err == nil {
			unit := "Days"
			if days == 1 {
				unit = "Day"
			}
			stats.Streak = strconv.Itoa(days) + " " + unit
			updated = true
		}
	}

	if matches := scoreRegex.FindStringSubmatch(normalized); len(matches) >= 3 {
		scoreStr := matches[1]
		if scoreStr == "" {
			scoreStr = matches[2]
		}
		if score, err := strconv.Atoi(scoreStr); err == nil {
			stats.CapabilityScore = score
			updated = true
		}
	}

	return updated
}

func normalizeRank(raw string) string {
	fields := strings.Fields(raw)
	if len(fields) == 2 {
		return "Top " + fields[1]
	}
	return raw
}
