package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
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
			Name       string                 `json:"name"`
			Artist     string                 `json:"artist"`
			ArtistName string                 `json:"artist_name"`
			MBID       string                 `json:"mbid"`
			ID         string                 `json:"id"`
			Monitored  *bool                  `json:"monitored"`
			RuleMode   string                 `json:"rule_mode"`
			PresetName string                 `json:"preset_name"`
			Rule       *domain.MonitoringRule `json:"rule"`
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
			out = append(out, ArtistListEntry{
				Name:           strings.TrimSpace(name),
				MBID:           mbid,
				Monitored:      obj.Monitored,
				RuleMode:       strings.ToLower(strings.TrimSpace(obj.RuleMode)),
				RulePresetName: strings.TrimSpace(obj.PresetName),
				Rule:           obj.Rule,
			})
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
	entry := ArtistListEntry{Name: name, MBID: mbid}
	if len(cols) >= 6 {
		entry = parseDetailedArtistCSVCols(cols, name, mbid)
	}
	return entry, true
}

func splitPipeOrSemi(raw string) []string {
	var out []string
	for _, p := range strings.FieldsFunc(raw, func(r rune) bool { return r == '|' || r == ';' }) {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func parseDetailedArtistCSVCols(cols []string, name, mbid string) ArtistListEntry {
	entry := ArtistListEntry{Name: name, MBID: mbid}
	if len(cols) > 2 && cols[2] != "" {
		v := strings.EqualFold(cols[2], "true") || cols[2] == "1" || strings.EqualFold(cols[2], "monitored")
		entry.Monitored = &v
	}
	if len(cols) > 3 {
		entry.RuleMode = strings.ToLower(strings.TrimSpace(cols[3]))
	}
	if len(cols) > 4 {
		entry.RulePresetName = strings.TrimSpace(cols[4])
	}
	if len(cols) <= 5 || cols[5] == "" {
		return entry
	}
	r := domain.MonitoringRule{Scope: domain.MonitoringScope(strings.ToLower(strings.TrimSpace(cols[5])))}
	if len(cols) > 6 {
		r.PrimaryTypes = splitPipeOrSemi(cols[6])
	}
	if len(cols) > 7 {
		r.SecondaryTypes = splitPipeOrSemi(cols[7])
	}
	if len(cols) > 8 {
		r.QualityProfile = domain.QualityProfile(strings.TrimSpace(cols[8]))
	}
	if len(cols) > 9 {
		r.CutoffTier = strings.TrimSpace(cols[9])
	}
	if len(cols) > 10 {
		r.MaxTier = strings.TrimSpace(cols[10])
	}
	if len(cols) > 11 {
		r.TierOrder = strings.TrimSpace(cols[11])
	}
	entry.Rule = &r
	return entry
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
	case strings.Contains(line, ","):
		sep = ','
	case strings.Contains(line, "|"):
		sep = '|'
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
		out = append(out, ArtistListEntry{
			Name:           name,
			MBID:           mbid,
			Monitored:      e.Monitored,
			RuleMode:       e.RuleMode,
			RulePresetName: e.RulePresetName,
			Rule:           e.Rule,
		})
	}
	return out
}

func resolveImportedArtistAssignment(e ArtistListEntry, fallbackRule domain.MonitoringRule, presetByName map[string]int64) domain.ArtistRuleAssignment {
	switch domain.RuleMode(strings.ToLower(strings.TrimSpace(e.RuleMode))) {
	case domain.RuleModeDefault:
		return domain.ArtistRuleAssignment{Mode: domain.RuleModeDefault}
	case domain.RuleModePreset:
		if id, ok := presetByName[strings.ToLower(strings.TrimSpace(e.RulePresetName))]; ok && id > 0 {
			return domain.ArtistRuleAssignment{Mode: domain.RuleModePreset, PresetID: id, PresetName: e.RulePresetName}
		}
		if e.Rule != nil && strings.TrimSpace(string(e.Rule.Scope)) != "" {
			return domain.ArtistRuleAssignment{Mode: domain.RuleModeCustom, Rule: *e.Rule}
		}
		return domain.ArtistRuleAssignment{Mode: domain.RuleModeDefault}
	case domain.RuleModeCustom:
		if e.Rule != nil && strings.TrimSpace(string(e.Rule.Scope)) != "" {
			return domain.ArtistRuleAssignment{Mode: domain.RuleModeCustom, Rule: *e.Rule}
		}
	}
	if e.Rule != nil && strings.TrimSpace(string(e.Rule.Scope)) != "" {
		return domain.ArtistRuleAssignment{Mode: domain.RuleModeCustom, Rule: *e.Rule}
	}
	if strings.TrimSpace(string(fallbackRule.Scope)) != "" {
		return domain.ArtistRuleAssignment{Mode: domain.RuleModeCustom, Rule: fallbackRule}
	}
	return domain.ArtistRuleAssignment{Mode: domain.RuleModeDefault}
}

// ExportArtistList formats tracked artists into txt, csv, or json (with optional monitoring details).
func ExportArtistList(artists []ArtistRow, format string, includeDetails bool) ([]byte, string, string, error) {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "json":
		entries := make([]ArtistListEntry, 0, len(artists))
		for _, a := range artists {
			e := ArtistListEntry{Name: a.Name, MBID: a.MBID}
			if includeDetails {
				mon := a.Monitored
				r := a.Rule
				e.Monitored = &mon
				e.RuleMode = a.RuleMode
				e.RulePresetName = a.RulePresetName
				e.Rule = &r
			}
			entries = append(entries, e)
		}
		raw, err := json.MarshalIndent(entries, "", "  ")
		if err != nil {
			return nil, "", "", fmt.Errorf("export artists json: %w", err)
		}
		return raw, "application/json; charset=utf-8", "artists.json", nil
	case "csv":
		var buf bytes.Buffer
		w := csv.NewWriter(&buf)
		if includeDetails {
			_ = w.Write([]string{"name", "mbid", "monitored", "mode", "preset", "scope", "primary_types", "secondary_types", "quality_profile", "cutoff_tier", "max_tier", "tier_order"})
		} else {
			_ = w.Write([]string{"name", "mbid"})
		}
		for _, a := range artists {
			if !includeDetails {
				_ = w.Write([]string{a.Name, a.MBID})
				continue
			}
			mon := "false"
			if a.Monitored {
				mon = "true"
			}
			_ = w.Write([]string{
				a.Name, a.MBID, mon, a.RuleMode, a.RulePresetName, string(a.Rule.Scope),
				strings.Join(a.Rule.PrimaryTypes, ";"), strings.Join(a.Rule.SecondaryTypes, ";"),
				string(a.Rule.QualityProfile), a.Rule.CutoffTier, a.Rule.MaxTier, a.Rule.TierOrder,
			})
		}
		w.Flush()
		return buf.Bytes(), "text/csv; charset=utf-8", "artists.csv", w.Error()
	default: // txt
		var buf bytes.Buffer
		if includeDetails {
			buf.WriteString("# name,mbid,monitored,mode,preset,scope,primary_types,secondary_types,quality_profile,cutoff_tier,max_tier,tier_order\n")
			w := csv.NewWriter(&buf)
			for _, a := range artists {
				mon := "false"
				if a.Monitored {
					mon = "true"
				}
				_ = w.Write([]string{
					a.Name, a.MBID, mon, a.RuleMode, a.RulePresetName, string(a.Rule.Scope),
					strings.Join(a.Rule.PrimaryTypes, ";"), strings.Join(a.Rule.SecondaryTypes, ";"),
					string(a.Rule.QualityProfile), a.Rule.CutoffTier, a.Rule.MaxTier, a.Rule.TierOrder,
				})
			}
			w.Flush()
			return buf.Bytes(), "text/plain; charset=utf-8", "artists.txt", w.Error()
		}
		for _, a := range artists {
			if a.MBID != "" {
				buf.WriteString(a.Name + "," + a.MBID + "\n")
			} else {
				buf.WriteString(a.Name + "\n")
			}
		}
		return buf.Bytes(), "text/plain; charset=utf-8", "artists.txt", nil
	}
}

// ImportArtistList adds parsed artist entries immediately when MBID+name are
// present (or locally known) and queues remaining entries for async MusicBrainz
// resolution using the deduped catalog fetcher.
func (b *StoreBackend) ImportArtistList(ctx context.Context, entries []ArtistListEntry, rule domain.MonitoringRule) (ArtistListImportResult, error) {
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

	presetByName := make(map[string]int64)
	if presets, pErr := b.ListMonitoringPresets(ctx); pErr == nil {
		for _, p := range presets {
			presetByName[strings.ToLower(strings.TrimSpace(p.Name))] = p.ID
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
			asgn := resolveImportedArtistAssignment(e, rule, presetByName)
			if err := b.AddArtist(ctx, mbid, name, asgn); err != nil {
				return res, err
			}
			if e.Monitored != nil && !*e.Monitored {
				_ = b.ToggleArtist(ctx, mbid)
			}
			res.Added++
			continue
		}
		if mbid != "" || name != "" {
			pending = append(pending, ArtistListEntry{
				Name:           name,
				MBID:           mbid,
				Monitored:      e.Monitored,
				RuleMode:       e.RuleMode,
				RulePresetName: e.RulePresetName,
				Rule:           e.Rule,
			})
		} else {
			res.Skipped++
		}
	}

	if len(pending) > 0 && b.catalog != nil {
		res.QueuedResolve = len(pending)
		b.goTracked(ctx, func(bgCtx context.Context) {
			b.resolveArtistImportQueue(bgCtx, pending, rule, presetByName)
		})
	} else {
		res.Skipped += len(pending)
	}
	return res, nil
}

func (b *StoreBackend) resolveArtistImportQueue(parentCtx context.Context, entries []ArtistListEntry, rule domain.MonitoringRule, presetByName map[string]int64) {
	b.mu.RLock()
	fetcher := b.catalog
	b.mu.RUnlock()
	if fetcher == nil {
		return
	}
	timeout := max(time.Duration(len(entries))*5*time.Second, 2*time.Minute)
	ctx, cancel := context.WithTimeout(parentCtx, timeout)
	defer cancel()

	log.Printf("artist import queue started entries=%d", len(entries))
	added, failed, skipped := 0, 0, 0
	canceled := false
	defer func() {
		log.Printf("artist import queue completed added=%d failed=%d skipped=%d canceled=%t", added, failed, skipped, canceled)
	}()

	for i, e := range entries {
		if ctx.Err() != nil {
			canceled = true
			skipped += len(entries) - i
			return
		}
		mbid, name, blocked := resolveArtistImportEntry(ctx, fetcher, e)
		if blocked {
			failed++
			canceled = true
			skipped += len(entries) - i - 1
			return
		}
		if !domain.IsValidMBID(mbid) || name == "" {
			failed++
			log.Printf("WARN artist import queue lookup failed for name=%q mbid=%q", e.Name, e.MBID)
			continue
		}
		asgn := resolveImportedArtistAssignment(e, rule, presetByName)
		if err := b.AddArtist(ctx, mbid, name, asgn); err != nil {
			failed++
			log.Printf("WARN artist import queue AddArtist failed for %s (%s): %v", name, mbid, err)
			continue
		}
		if e.Monitored != nil && !*e.Monitored {
			_ = b.ToggleArtist(ctx, mbid)
		}
		added++
	}
}

func resolveArtistImportEntry(ctx context.Context, fetcher CatalogFetcher, e ArtistListEntry) (mbid, name string, blocked bool) {
	mbid, name = e.MBID, e.Name
	if mbid != "" && name == "" {
		var (
			prof mb.ArtistProfile
			err  error
		)
		if bf, ok := fetcher.(interface {
			GetArtistBasic(ctx context.Context, mbid string) (mb.ArtistProfile, error)
		}); ok {
			prof, err = bf.GetArtistBasic(ctx, mbid)
		} else {
			prof, err = fetcher.GetArtistProfile(ctx, mbid)
		}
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
