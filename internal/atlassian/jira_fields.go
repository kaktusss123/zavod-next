package atlassian

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	customSchemaEpicLink    = "com.pyxis.greenhopper.jira:gh-epic-link"
	customSchemaEpicName    = "com.pyxis.greenhopper.jira:gh-epic-label"
	customSchemaParentLink  = "com.atlassian.jpo:jpo-custom-field-parent"
	customSchemaStoryPoints = "com.pyxis.greenhopper.jira:jsw-story-points"
	customSchemaFloat       = "com.atlassian.jira.plugin.system.customfieldtypes:float"

	maxDiscoveredCustomFields = 4
)

var customFieldIDPattern = regexp.MustCompile(`^customfield_([1-9][0-9]{0,11})$`)

type jiraFieldMap struct {
	epicLinkIDs    []string
	epicNameIDs    []string
	parentLinkIDs  []string
	storyPointsIDs []string
}

func (m jiraFieldMap) requestIDs() []string {
	total := len(m.epicLinkIDs) + len(m.epicNameIDs) + len(m.parentLinkIDs) + len(m.storyPointsIDs)
	if total == 0 {
		return nil
	}
	seen := make(map[string]struct{}, total)
	out := make([]string, 0, total)
	for _, group := range [][]string{m.epicLinkIDs, m.epicNameIDs, m.parentLinkIDs, m.storyPointsIDs} {
		for _, id := range group {
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}
			out = append(out, id)
		}
	}
	return out
}

type jiraFieldMeta struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Custom bool   `json:"custom"`
	Schema struct {
		Type   string `json:"type"`
		Custom string `json:"custom"`
	} `json:"schema"`
}

func (s *Service) jiraFields(ctx context.Context, c *connection) (jiraFieldMap, error) {
	c.fieldsMu.Lock()
	if c.fieldsReady {
		cached := c.fields
		c.fieldsMu.Unlock()
		return cached, nil
	}
	c.fieldsMu.Unlock()

	var raw []jiraFieldMeta
	err := s.request(ctx, c, "/rest/api/2/field", nil, nil, &raw)
	if err != nil {
		if errors.Is(err, errRevoked) || errors.Is(err, errCredentials) {
			return jiraFieldMap{}, err
		}
		// Cache empty discovery only for permanent endpoint unavailability (403/404);
		// transient failures degrade gracefully without poisoning future calls.
		if errors.Is(err, errUnavailable) {
			c.fieldsMu.Lock()
			if !c.fieldsReady {
				c.fieldsReady = true
			}
			c.fieldsMu.Unlock()
		}
		return jiraFieldMap{}, nil
	}

	discovered := classifyJiraFields(raw)
	c.fieldsMu.Lock()
	if !c.fieldsReady {
		c.fields = discovered
		c.fieldsReady = true
	}
	cached := c.fields
	c.fieldsMu.Unlock()
	return cached, nil
}

func classifyJiraFields(fields []jiraFieldMeta) jiraFieldMap {
	var epicLinks, epicNames, parentLinks, jswPoints, floatPoints []string
	for _, f := range fields {
		id := strings.TrimSpace(f.ID)
		if !customFieldIDPattern.MatchString(id) {
			continue
		}
		schema := strings.TrimSpace(f.Schema.Custom)
		name := strings.TrimSpace(f.Name)
		switch schema {
		case customSchemaEpicLink:
			epicLinks = append(epicLinks, id)
		case customSchemaEpicName:
			epicNames = append(epicNames, id)
		case customSchemaParentLink:
			parentLinks = append(parentLinks, id)
		case customSchemaStoryPoints:
			jswPoints = append(jswPoints, id)
		case customSchemaFloat:
			if strings.EqualFold(name, "Story Points") || strings.EqualFold(name, "Story point estimate") {
				floatPoints = append(floatPoints, id)
			}
		}
	}
	points := append(sortAndCapFieldIDs(jswPoints), sortAndCapFieldIDs(floatPoints)...)
	if len(points) > maxDiscoveredCustomFields {
		points = points[:maxDiscoveredCustomFields]
	}
	return jiraFieldMap{
		epicLinkIDs:    sortAndCapFieldIDs(epicLinks),
		epicNameIDs:    sortAndCapFieldIDs(epicNames),
		parentLinkIDs:  sortAndCapFieldIDs(parentLinks),
		storyPointsIDs: points,
	}
}

func sortAndCapFieldIDs(ids []string) []string {
	if len(ids) == 0 {
		return nil
	}
	slices.SortFunc(ids, func(a, b string) int {
		na, _ := customFieldNum(a)
		nb, _ := customFieldNum(b)
		return cmp.Compare(na, nb)
	})
	ids = slices.Compact(ids)
	if len(ids) > maxDiscoveredCustomFields {
		ids = ids[:maxDiscoveredCustomFields]
	}
	return ids
}

func customFieldNum(id string) (uint64, bool) {
	m := customFieldIDPattern.FindStringSubmatch(id)
	if m == nil {
		return 0, false
	}
	n, err := strconv.ParseUint(m[1], 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}

func epicChildrenJQL(c *connection, fmap jiraFieldMap, epicKey string) string {
	if c.Edition == cloud {
		return `parent = "` + epicKey + `"`
	}
	if len(fmap.epicLinkIDs) == 0 {
		return `"Epic Link" = "` + epicKey + `"`
	}
	parts := make([]string, 0, len(fmap.epicLinkIDs))
	for _, id := range fmap.epicLinkIDs {
		if m := customFieldIDPattern.FindStringSubmatch(id); m != nil {
			parts = append(parts, `cf[`+m[1]+`] = "`+epicKey+`"`)
		}
	}
	if len(parts) == 0 {
		return `"Epic Link" = "` + epicKey + `"`
	}
	if len(parts) == 1 {
		return parts[0]
	}
	return "(" + strings.Join(parts, " OR ") + ")"
}

func isEpicIssue(it jiraIssueType, epicName string) bool {
	if it.HierarchyLevel != nil && *it.HierarchyLevel == 1 {
		return true
	}
	if strings.TrimSpace(epicName) != "" {
		return true
	}
	name := strings.TrimSpace(it.Name)
	return strings.EqualFold(name, "Epic") || strings.EqualFold(name, "Эпик")
}

func extractCustomString(raw map[string]json.RawMessage, ids []string) string {
	for _, id := range ids {
		val, ok := raw[id]
		if !ok || len(val) == 0 || string(val) == "null" {
			continue
		}
		var s string
		if json.Unmarshal(val, &s) == nil {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

// extractCustomIssueKey extracts a canonical Jira issue key from either a plain
// string custom field (gh-epic-link, DC Parent Link) or an object wrapper
// (Advanced Roadmaps / JPO Parent Link {"key":...} or {"data":{"key":...}}).
func extractCustomIssueKey(raw map[string]json.RawMessage, ids []string) string {
	for _, id := range ids {
		val, ok := raw[id]
		if !ok || len(val) == 0 || string(val) == "null" {
			continue
		}
		var s string
		if json.Unmarshal(val, &s) == nil {
			key := strings.ToUpper(strings.TrimSpace(s))
			if domain.JiraProjectKey(key) != "" {
				return key
			}
			continue
		}
		var obj struct {
			Key  string `json:"key"`
			Data struct {
				Key string `json:"key"`
			} `json:"data"`
		}
		if json.Unmarshal(val, &obj) == nil {
			for _, candidate := range []string{obj.Key, obj.Data.Key} {
				key := strings.ToUpper(strings.TrimSpace(candidate))
				if domain.JiraProjectKey(key) != "" {
					return key
				}
			}
		}
	}
	return ""
}

func extractCustomFloat(raw map[string]json.RawMessage, ids []string) *float64 {
	for _, id := range ids {
		val, ok := raw[id]
		if !ok || len(val) == 0 || string(val) == "null" {
			continue
		}
		var n float64
		if json.Unmarshal(val, &n) == nil && !math.IsNaN(n) && !math.IsInf(n, 0) {
			return &n
		}
	}
	return nil
}

// hasAmbiguousUnparenthesizedOR reports whether a Jira text search query mixes
// top-level Lucene OR with implicit or explicit AND outside parentheses. In
// Jira's Lucene QueryParser (default AND), "service a OR b" parses as
// "+service (SHOULD a) (SHOULD b)", silently ignoring a and b.
func hasAmbiguousUnparenthesizedOR(text string) bool {
	type tokenKind int
	const (
		tokTerm tokenKind = iota
		tokOR
		tokAND
		tokNOT
	)
	var tokens []tokenKind
	inQuote := false
	parenDepth := 0
	inToken := false
	for i := 0; i < len(text); {
		b := text[i]
		if inQuote {
			if b == '\\' && i+1 < len(text) {
				i += 2
				continue
			}
			if b == '"' {
				inQuote = false
			}
			i++
			continue
		}
		if parenDepth > 0 {
			switch b {
			case '"':
				inQuote = true
			case '(':
				parenDepth++
			case ')':
				parenDepth--
			}
			i++
			continue
		}
		switch b {
		case ' ', '\t', '\r', '\n':
			inToken = false
			i++
		case '"':
			inQuote = true
			if !inToken {
				tokens = append(tokens, tokTerm)
				inToken = true
			}
			i++
		case '(':
			parenDepth = 1
			if !inToken {
				tokens = append(tokens, tokTerm)
				inToken = true
			}
			i++
		case ')':
			i++
		default:
			start := i
			for i < len(text) {
				c := text[i]
				if c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '"' || c == '(' || c == ')' {
					break
				}
				i++
			}
			word := text[start:i]
			switch word {
			case "OR", "||":
				tokens = append(tokens, tokOR)
				inToken = false
			case "AND", "&&":
				tokens = append(tokens, tokAND)
				inToken = false
			case "NOT":
				tokens = append(tokens, tokNOT)
				inToken = false
			default:
				if !inToken {
					tokens = append(tokens, tokTerm)
					inToken = true
				}
			}
		}
	}
	hasOR := false
	hasAND := false
	hasImplicitAND := false
	prevWasTerm := false
	for _, tok := range tokens {
		switch tok {
		case tokOR:
			hasOR = true
			prevWasTerm = false
		case tokAND:
			hasAND = true
			prevWasTerm = false
		case tokNOT:
			// Unary prefix NOT does not reset a preceding implicit-AND boundary:
			// "A NOT B OR C" still mixes implicit AND with OR.
		case tokTerm:
			if prevWasTerm {
				hasImplicitAND = true
			}
			prevWasTerm = true
		}
	}
	return hasOR && (hasAND || hasImplicitAND)
}
