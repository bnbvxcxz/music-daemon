package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
)

// ParseArtistListInput parses a formatted artist list (.txt, .csv, or .json)
// into deduplicated ArtistListEntry values. Comments (# or //) and blank lines
// are ignored.
func ParseArtistListInput(raw []byte) []ArtistListEntry {
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf")))
	if len(trimmed) == 0 {
		return nil
	}
	if trimmed[0] == '[' {
		if parsed := parseArtistListJSON(trimmed); len(parsed) > 0 {
			return DedupeArtistEntries(parsed)
		}
	}

	var entries []ArtistListEntry
	sc := bufio.NewScanner(bytes.NewReader(trimmed))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "//") {
			continue
		}
		if entry, ok := parseArtistListLine(line, len(entries) == 0); ok {
			entries = append(entries, entry)
		}
	}
	return DedupeArtistEntries(entries)
}

func parseArtistListJSON(raw []byte) []ArtistListEntry {
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil
	}
	out := make([]ArtistListEntry, 0, len(items))
	for _, it := range items {
		var s string
		if err := json.Unmarshal(it, &s); err == nil {
			if e, ok := parseArtistListLine(s, false); ok {
				out = append(out, e)
			}
			continue
		}
		var obj struct {
			Name       string `json:"name"`
			Artist     string `json:"artist"`
			ArtistName string `json:"artist_name"`
			MBID       string `json:"mbid"`
			ID         string `json:"id"`
		}
		if err := json.Unmarshal(it, &obj); err != nil {
			continue
		}
		name := domain.FirstNonEmpty(obj.Name, obj.Artist, obj.ArtistName)
		mbid := domain.NormalizeMBID(domain.FirstNonEmpty(obj.MBID, obj.ID))
		if !domain.IsValidMBID(mbid) {
			mbid = ""
		}
		if name != "" || mbid != "" {
			out = append(out, ArtistListEntry{Name: strings.TrimSpace(name), MBID: mbid})
		}
	}
	return out
}

func parseArtistListLine(line string, firstLine bool) (ArtistListEntry, bool) {
	cols := splitArtistLineFields(line)
	if len(cols) == 0 {
		return ArtistListEntry{}, false
	}
	if firstLine && isArtistHeaderRow(cols) {
		return ArtistListEntry{}, false
	}

	var mbid, name string
	for _, col := range cols {
		if norm := domain.NormalizeMBID(col); mbid == "" && domain.IsValidMBID(norm) {
			mbid = norm
			continue
		}
		if col != "" {
			if name == "" {
				name = col
			}
		}
	}
	if mbid == "" && name == "" {
		return ArtistListEntry{}, false
	}
	return ArtistListEntry{Name: name, MBID: mbid}, true
}

func isArtistHeaderRow(cols []string) bool {
	if len(cols) < 2 {
		return false
	}
	c0 := strings.ToLower(strings.TrimSpace(cols[0]))
	c1 := strings.ToLower(strings.TrimSpace(cols[1]))
	return (c0 == "name" || c0 == "artist" || c0 == "artist_name") &&
		(c1 == "mbid" || c1 == "artist_mbid" || c1 == "id" || c1 == "musicbrainz_id")
}

func splitArtistLineFields(line string) []string {
	sep := rune(0)
	switch {
	case strings.Contains(line, "\t"):
		sep = '\t'
	case strings.Contains(line, "|"):
		sep = '|'
	case strings.Contains(line, ","):
		sep = ','
	}
	if sep == 0 {
		return []string{strings.TrimSpace(line)}
	}
	r := csv.NewReader(strings.NewReader(line))
	r.Comma = sep
	r.LazyQuotes = true
	r.TrimLeadingSpace = true
	cols, err := r.Read()
	if err != nil {
		raw := strings.Split(line, string(sep))
		out := make([]string, 0, len(raw))
		for _, c := range raw {
			out = append(out, strings.TrimSpace(c))
		}
		return out
	}
	for i := range cols {
		cols[i] = strings.TrimSpace(cols[i])
	}
	return cols
}

// DedupeArtistEntries deduplicates parsed artist import entries.
func DedupeArtistEntries(in []ArtistListEntry) []ArtistListEntry {
	seen := make(map[string]struct{}, len(in))
	out := make([]ArtistListEntry, 0, len(in))
	for _, e := range in {
		name := strings.TrimSpace(e.Name)
		mbid := domain.NormalizeMBID(e.MBID)
		if !domain.IsValidMBID(mbid) {
			mbid = ""
		}
		if name == "" && mbid == "" {
			continue
		}
		key := mbid
		if key == "" {
			key = "name:" + strings.ToLower(name)
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, ArtistListEntry{Name: name, MBID: mbid})
	}
	return out
}

// ImportArtistList adds parsed artist entries immediately when MBID+name are
// present (or locally known) and queues remaining entries for async MusicBrainz
// resolution using the deduped catalog fetcher.
func (b *StoreBackend) ImportArtistList(ctx context.Context, entries []ArtistListEntry, rule MonitoringRule) (ArtistListImportResult, error) {
	var res ArtistListImportResult
	if len(entries) == 0 {
		return res, nil
	}
	knownByName := make(map[string]ArtistRow)
	if rows, err := b.ListArtists(ctx); err == nil {
		for _, a := range rows {
			knownByName[strings.ToLower(strings.TrimSpace(a.Name))] = a
		}
	}

	var pending []ArtistListEntry
	for _, e := range entries {
		mbid := domain.NormalizeMBID(e.MBID)
		if !domain.IsValidMBID(mbid) {
			mbid = ""
		}
		name := strings.TrimSpace(e.Name)
		if mbid == "" && name != "" {
			if existing, ok := knownByName[strings.ToLower(name)]; ok && domain.IsValidMBID(existing.MBID) {
				mbid = existing.MBID
				name = existing.Name
			}
		}
		if mbid != "" && name != "" {
			if err := b.AddArtistWithRule(ctx, mbid, name, rule); err != nil {
				return res, err
			}
			res.Added++
			continue
		}
		if mbid != "" || name != "" {
			pending = append(pending, ArtistListEntry{Name: name, MBID: mbid})
		} else {
			res.Skipped++
		}
	}

	if len(pending) > 0 && b.catalog != nil {
		res.QueuedResolve = len(pending)
		go b.resolveArtistImportQueue(b.bgCtxOr(ctx), pending, rule)
	} else {
		res.Skipped += len(pending)
	}
	return res, nil
}

func (b *StoreBackend) resolveArtistImportQueue(parentCtx context.Context, entries []ArtistListEntry, rule MonitoringRule) {
	b.mu.RLock()
	fetcher := b.catalog
	b.mu.RUnlock()
	if fetcher == nil {
		return
	}
	timeout := max(time.Duration(len(entries))*5*time.Second, 2*time.Minute)
	ctx, cancel := context.WithTimeout(parentCtx, timeout)
	defer cancel()

	for _, e := range entries {
		if ctx.Err() != nil {
			return
		}
		mbid, name, blocked := resolveArtistImportEntry(ctx, fetcher, e)
		if blocked {
			return
		}
		if domain.IsValidMBID(mbid) && name != "" {
			_ = b.AddArtistWithRule(ctx, mbid, name, rule)
		}
	}
}

func resolveArtistImportEntry(ctx context.Context, fetcher CatalogFetcher, e ArtistListEntry) (mbid, name string, blocked bool) {
	mbid, name = e.MBID, e.Name
	if mbid != "" && name == "" {
		prof, err := fetcher.GetArtistProfile(ctx, mbid)
		if err != nil {
			if isMBBlockedErr(err) {
				log.Printf("WARN artist import queue paused on upstream block: %v", err)
				return "", "", true
			}
			return "", "", false
		}
		return mbid, strings.TrimSpace(prof.Name), false
	}
	if mbid == "" && name != "" {
		searchRes, err := fetcher.SearchCatalog(ctx, name)
		if err != nil {
			if isMBBlockedErr(err) {
				log.Printf("WARN artist import queue paused on upstream block: %v", err)
				return "", "", true
			}
			return "", "", false
		}
		return pickMatchedArtist(name, searchRes.Artists)
	}
	return mbid, name, false
}

func pickMatchedArtist(name string, artists []mb.ArtistSearchHit) (string, string, bool) {
	if len(artists) == 0 {
		return "", "", false
	}
	picked := artists[0]
	for _, cand := range artists {
		if strings.EqualFold(strings.TrimSpace(cand.Name), name) {
			picked = cand
			break
		}
	}
	resolvedName := strings.TrimSpace(picked.Name)
	if resolvedName == "" {
		resolvedName = name
	}
	return domain.NormalizeMBID(picked.MBID), resolvedName, false
}

func isMBBlockedErr(err error) bool {
	if errors.Is(err, mb.ErrUpstreamPaused) {
		return true
	}
	var se *httpclient.HTTPStatusError
	return errors.As(err, &se) && (se.IsForbidden() || se.IsRateLimited())
}
