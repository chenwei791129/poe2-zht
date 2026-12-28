package patcher

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const (
	uiSettingsTarget = "metadata/ui/uisettings.japanese.xml"
	uiSettingsSource = "metadata/ui/uisettings.traditional chinese.xml"
	maxCachedBundles = 8
)

var localeFolder = regexp.MustCompile(`(^|/)(japanese|traditional chinese)/`)

type pairKind int

const (
	tablePair pairKind = iota
	imagePair
	uiPair
)

type assetPair struct {
	target, source string
	kind           pairKind
}

type targets struct {
	pairs        []assetPair
	descriptions []string
	unmatched    int
}

// Plan summarises what a patch changes, or would change.
type Plan struct {
	Tables, Images, UISettings          int
	Descriptions, DescriptionChanges    int
	LocalizedSegments, InsertedSegments int
	FallbackSegments                    int
	Redirects, Unmatched                int
	Skipped                             []string

	overlay []overlayItem
}

type overlayItem struct {
	cursor int
	data   []byte
}

func collectTargets(index *bundleIndex) (targets, error) {
	japanese, traditional := map[string]bool{}, map[string]bool{}
	var result targets
	hasUITarget, hasUISource := false, false

	err := index.forEachPath(func(p string) {
		switch {
		case p == uiSettingsTarget:
			hasUITarget = true
		case p == uiSettingsSource:
			hasUISource = true
		case strings.HasPrefix(p, "data/statdescriptions/") && strings.HasSuffix(p, ".csd"):
			result.descriptions = append(result.descriptions, p)
		case strings.HasSuffix(p, ".datcl64"), strings.HasSuffix(p, ".dds"), strings.HasSuffix(p, ".dds.header"):
			match := localeFolder.FindStringSubmatch(p)
			if match == nil {
				return
			}
			if match[2] == "japanese" {
				japanese[p] = true
			} else {
				traditional[p] = true
			}
		}
	})
	if err != nil {
		return result, err
	}

	hasTable := false
	for target := range japanese {
		// The first locale folder is "japanese", so the first match is the one to swap.
		source := strings.Replace("/"+target, "/japanese/", "/traditional chinese/", 1)[1:]
		pair := assetPair{target, source, tablePair}
		matched := traditional[source]
		if !strings.HasSuffix(target, ".datcl64") {
			// An image and its header must be redirected together or not at all.
			pair.kind = imagePair
			targetImage, sourceImage := strings.TrimSuffix(target, ".header"), strings.TrimSuffix(source, ".header")
			matched = matched && japanese[targetImage] && traditional[sourceImage] &&
				japanese[targetImage+".header"] == traditional[sourceImage+".header"]
		}
		if !matched {
			result.unmatched++
			continue
		}
		hasTable = hasTable || pair.kind == tablePair
		result.pairs = append(result.pairs, pair)
	}
	if !hasTable || len(result.descriptions) == 0 {
		return result, errors.New("Bundles2 索引中找不到可配對的日文/繁中 .datcl64 文字表或 .csd 說明檔")
	}
	slices.SortFunc(result.pairs, func(a, b assetPair) int { return strings.Compare(a.target, b.target) })
	if hasUITarget && hasUISource {
		result.pairs = append(result.pairs, assetPair{uiSettingsTarget, uiSettingsSource, uiPair})
	}
	slices.Sort(result.descriptions)
	result.descriptions = slices.Compact(result.descriptions)
	return result, nil
}

// newAssetReader returns a function reading the asset at an index cursor, caching recent bundles.
func newAssetReader(bundlesDir string, index *bundleIndex) func(cursor int) ([]byte, error) {
	cache := map[int][]byte{}
	var order []int
	return func(cursor int) ([]byte, error) {
		entry := index.entry(cursor) // locate already checked the range against the recorded bundle size
		data, ok := cache[entry.bundle]
		if !ok {
			bundle := index.bundles[entry.bundle]
			raw, err := os.ReadFile(filepath.Join(bundlesDir, bundle.name+".bundle.bin"))
			if err != nil {
				return nil, err
			}
			if data, _, err = decodeBundle(raw); err != nil {
				return nil, fmt.Errorf("%s: %w", bundle.name, err)
			}
			if len(data) != bundle.size {
				return nil, fmt.Errorf("Bundle 大小與索引不符：%s (%d !== %d)", bundle.name, len(data), bundle.size)
			}
			if len(order) >= maxCachedBundles {
				delete(cache, order[0])
				order = order[1:]
			}
			cache[entry.bundle] = data
			order = append(order, entry.bundle)
		}
		return data[entry.offset : entry.offset+entry.size], nil
	}
}

// planPatch pairs up assets and applies the redirects to the in-memory index. Rewritten .csd files
// are returned in the plan for the overlay bundle.
func planPatch(bundlesDir string, index *bundleIndex) (*Plan, error) {
	found, err := collectTargets(index)
	if err != nil {
		return nil, err
	}
	paths := slices.Clone(found.descriptions)
	for _, pair := range found.pairs {
		paths = append(paths, pair.target, pair.source)
	}
	locations, err := index.locate(paths)
	if err != nil {
		return nil, err
	}
	read := newAssetReader(bundlesDir, index)
	plan := &Plan{Descriptions: len(found.descriptions), Unmatched: found.unmatched, Skipped: []string{}}

	for _, pair := range found.pairs {
		target, source := locations[pair.target], locations[pair.source]
		switch pair.kind {
		case tablePair:
			localized, err := read(source)
			if err != nil {
				return nil, err
			}
			original, err := read(target)
			if err != nil {
				return nil, err
			}
			ok, err := isCompatibleTable(path.Base(pair.target), original, localized)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", pair.target, err)
			}
			if !ok {
				plan.Skipped = append(plan.Skipped, pair.target)
				continue
			}
			plan.Tables++
		case imagePair:
			plan.Images++
		case uiPair:
			plan.UISettings++
		}
		if entry := index.entry(source); index.entry(target) != entry {
			plan.Redirects++
			index.setEntry(target, entry)
		}
	}

	for _, description := range found.descriptions {
		cursor := locations[description]
		original, err := read(cursor)
		if err != nil {
			return nil, err
		}
		data, stats, err := injectTraditionalChinese(original, description, targetLocale)
		if err != nil {
			return nil, err
		}
		plan.LocalizedSegments += stats.withTraditional
		plan.InsertedSegments += stats.inserted
		plan.FallbackSegments += stats.fallback
		if stats.changed > 0 {
			plan.overlay = append(plan.overlay, overlayItem{cursor, data})
		}
	}
	plan.DescriptionChanges = len(plan.overlay)
	if plan.LocalizedSegments == 0 {
		return nil, errors.New("共用 .csd 說明檔中沒有任何可用的官方繁中段落")
	}
	return plan, nil
}

// overlayPayload concatenates the rewritten .csd files and points the index at them.
func (p *Plan) overlayPayload(index *bundleIndex) []byte {
	var payload []byte
	for _, item := range p.overlay {
		index.setEntry(item.cursor, fileEntry{len(index.bundles), len(payload), len(item.data)})
		payload = append(payload, item.data...)
	}
	index.bundles = append(index.bundles, bundleRecord{overlayBundle, len(payload)})
	return payload
}
