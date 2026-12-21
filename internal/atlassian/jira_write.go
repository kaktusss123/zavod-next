package atlassian

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	maxMetaItems       = 50
	maxMetaUsers       = 20
	maxMetaFieldValues = 25
	maxMetaBoards      = 5
	maxMetaSprints     = 30
)

var (
	errWriteDisabled      = fmt.Errorf("%w: Jira write access is disabled on this node", domain.ErrForbidden)
	jiraProjectKeyPattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,127}$`)
)

type Mutation struct {
	Operation string `json:"operation"`

	// Shared identifiers
	Key     string `json:"key,omitempty"`
	Project string `json:"project,omitempty"`

	// Transition fields
	To         string         `json:"to,omitempty"`
	Resolution string         `json:"resolution,omitempty"`
	Comment    string         `json:"comment,omitempty"`
	Fields     map[string]any `json:"fields,omitempty"`

	// Comment fields
	Body      string `json:"body,omitempty"`
	CommentID string `json:"commentId,omitempty"`

	// Issue create/update fields
	IssueType    string         `json:"issueType,omitempty"`
	Summary      *string        `json:"summary,omitempty"`
	Description  *string        `json:"description,omitempty"`
	Priority     *string        `json:"priority,omitempty"`
	Assignee     *string        `json:"assignee,omitempty"`
	DueDate      *string        `json:"dueDate,omitempty"`
	StoryPoints  *float64       `json:"storyPoints,omitempty"`
	EpicKey      *string        `json:"epicKey,omitempty"`
	ParentKey    *string        `json:"parentKey,omitempty"`
	EpicName     string         `json:"epicName,omitempty"`
	Labels       []string       `json:"labels,omitempty"`
	AddLabels    []string       `json:"addLabels,omitempty"`
	RemoveLabels []string       `json:"removeLabels,omitempty"`
	Components   *[]string      `json:"components,omitempty"`
	FixVersions  *[]string      `json:"fixVersions,omitempty"`
	SprintID     *string        `json:"sprintId,omitempty"`
	CustomFields map[string]any `json:"customFields,omitempty"`

	// Link fields
	Action    string `json:"action,omitempty"`
	TargetKey string `json:"targetKey,omitempty"`
	LinkType  string `json:"linkType,omitempty"`
	LinkID    string `json:"linkId,omitempty"`

	// Meta lookup fields
	VersionQuery     string `json:"versionQuery,omitempty"`
	UserQuery        string `json:"userQuery,omitempty"`
	IncludeLinkTypes bool   `json:"includeLinkTypes,omitempty"`
	IncludeSprints   bool   `json:"includeSprints,omitempty"`
	BoardQuery       string `json:"boardQuery,omitempty"`
}

type IssueMutationResult struct {
	ID              string      `json:"id,omitempty"`
	Key             string      `json:"key"`
	URL             string      `json:"url"`
	Title           string      `json:"title,omitempty"`
	IssueType       string      `json:"issueType,omitempty"`
	Status          string      `json:"status,omitempty"`
	StatusCategory  string      `json:"statusCategory,omitempty"`
	Resolution      string      `json:"resolution,omitempty"`
	Priority        string      `json:"priority,omitempty"`
	Assignee        string      `json:"assignee,omitempty"`
	Labels          []string    `json:"labels,omitempty"`
	Components      []string    `json:"components,omitempty"`
	FixVersions     []string    `json:"fixVersions,omitempty"`
	Sprints         []SprintRef `json:"sprints,omitempty"`
	TransitionedVia string      `json:"transitionedVia,omitempty"`
	SprintWarning   string      `json:"sprintWarning,omitempty"`
}

type CommentMutationResult struct {
	Key       string `json:"key"`
	CommentID string `json:"commentId"`
	Action    string `json:"action"`
	Author    string `json:"author,omitempty"`
	Updated   string `json:"updated,omitempty"`
	URL       string `json:"url"`
}

type LinkMutationResult struct {
	Action    string `json:"action"`
	Key       string `json:"key"`
	TargetKey string `json:"targetKey,omitempty"`
	LinkType  string `json:"linkType,omitempty"`
	LinkID    string `json:"linkId,omitempty"`
}

type JiraIssueTypeMeta struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Subtask bool   `json:"subtask,omitempty"`
}

type JiraLinkTypeMeta struct {
	ID      string `json:"id,omitempty"`
	Name    string `json:"name"`
	Outward string `json:"outward"`
	Inward  string `json:"inward"`
}

type JiraUserMeta struct {
	ID          string `json:"id"`
	DisplayName string `json:"displayName"`
	Email       string `json:"email,omitempty"`
}

type JiraProjectMeta struct {
	Project           string              `json:"project"`
	IssueTypes        []JiraIssueTypeMeta `json:"issueTypes,omitempty"`
	CreateFields      []JiraFieldSpec     `json:"createFields,omitempty"`
	Priorities        []JiraAllowedValue  `json:"priorities,omitempty"`
	Components        []string            `json:"components,omitempty"`
	Versions          []string            `json:"versions,omitempty"`
	VersionsTruncated bool                `json:"versionsTruncated,omitempty"`
	LinkTypes         []JiraLinkTypeMeta  `json:"linkTypes,omitempty"`
	Users             []JiraUserMeta      `json:"users,omitempty"`
	Sprints           []SprintRef         `json:"sprints,omitempty"`
	SprintsTruncated  bool                `json:"sprintsTruncated,omitempty"`
}

func (s *Service) Mutate(ctx context.Context, m Mutation) (any, error) {
	switch m.Operation {
	case JiraCreateIssue, JiraUpdateIssue, JiraTransitionIssue, JiraComment, JiraLinkIssues, JiraGetMeta:
	default:
		return nil, errors.New("unknown Jira write operation")
	}

	s.mu.Lock()
	c, err := s.load(jira)
	s.mu.Unlock()
	if err != nil {
		return nil, errStorage
	}
	if c == nil {
		return nil, errRevoked
	}
	if c.AccessMode != domain.AtlassianAccessReadWrite {
		return nil, errWriteDisabled
	}

	// Reject outbound payloads that contain the Atlassian credential.
	reqEncoded, err := json.Marshal(m)
	if err != nil {
		return nil, errors.New("invalid Jira write request")
	}
	quotedToken, _ := json.Marshal(c.Token)
	if bytes.Contains(reqEncoded, quotedToken[1:len(quotedToken)-1]) || c.containsCredential(string(reqEncoded)) {
		return nil, errors.New("request contains sensitive credential material")
	}

	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	var result any
	switch m.Operation {
	case JiraTransitionIssue:
		result, err = s.transitionIssue(ctx, c, m)
	case JiraComment:
		result, err = s.writeComment(ctx, c, m)
	case JiraCreateIssue:
		result, err = s.createIssue(ctx, c, m)
	case JiraUpdateIssue:
		result, err = s.updateIssue(ctx, c, m)
	case JiraLinkIssues:
		result, err = s.manageLinks(ctx, c, m)
	case JiraGetMeta:
		result, err = s.getProjectMeta(ctx, c, m)
	}
	if err != nil {
		if c.containsCredential(err.Error()) || strings.Contains(err.Error(), string(quotedToken[1:len(quotedToken)-1])) {
			return nil, errMalformed
		}
		return nil, err
	}

	encoded, err := json.Marshal(result)
	if err != nil || len(encoded) > maxResultBytes {
		return nil, errResultTooLarge
	}
	if bytes.Contains(encoded, quotedToken[1:len(quotedToken)-1]) || c.containsCredential(string(encoded)) {
		return nil, errMalformed
	}
	if !s.current(c) {
		return nil, errRevoked
	}
	return result, nil
}

func (s *Service) verifyIssueInScope(ctx context.Context, c *connection, rawKey string) (string, jiraIssueFields, error) {
	key := strings.ToUpper(strings.TrimSpace(rawKey))
	if !c.allows(domain.JiraProjectKey(key)) {
		return "", jiraIssueFields{}, errUnavailable
	}
	var issue jiraIssue
	if err := s.request(ctx, c, "/rest/api/2/issue/"+key, url.Values{"fields": {"project,summary,issuetype,status"}}, nil, &issue); err != nil {
		return "", jiraIssueFields{}, err
	}
	fields, err := issue.decode(c)
	if err != nil {
		return "", jiraIssueFields{}, err
	}
	return issue.Key, fields, nil
}

func (s *Service) listIssueTransitions(ctx context.Context, c *connection, key string) ([]JiraTransition, error) {
	var resp struct {
		Transitions []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
			To   struct {
				Name           string `json:"name"`
				StatusCategory struct {
					Key string `json:"key"`
				} `json:"statusCategory"`
			} `json:"to"`
			Fields map[string]jiraRawFieldSpec `json:"fields"`
		} `json:"transitions"`
	}
	if err := s.request(ctx, c, "/rest/api/2/issue/"+key+"/transitions", url.Values{"expand": {"transitions.fields"}}, nil, &resp); err != nil {
		return nil, err
	}
	out := make([]JiraTransition, 0, len(resp.Transitions))
	for _, tr := range resp.Transitions {
		id := strings.TrimSpace(tr.ID)
		name := strings.TrimSpace(tr.Name)
		if id == "" || name == "" {
			continue
		}
		var reqFields []JiraFieldSpec
		fieldOpts := make(map[string][]JiraAllowedValue)
		for fkey, rawSpec := range tr.Fields {
			if opts := parseAllowedValues(rawSpec.AllowedValues, 0); len(opts) > 0 {
				fieldOpts[strings.TrimSpace(fkey)] = opts
			}
			if !rawSpec.Required {
				continue
			}
			reqFields = append(reqFields, parseFieldSpec(fkey, rawSpec))
		}
		slices.SortFunc(reqFields, func(a, b JiraFieldSpec) int { return cmp.Compare(a.Key, b.Key) })
		out = append(out, JiraTransition{
			ID:               id,
			Name:             name,
			ToStatus:         strings.TrimSpace(tr.To.Name),
			ToStatusCategory: strings.TrimSpace(tr.To.StatusCategory.Key),
			RequiredFields:   reqFields,
			fieldOptions:     fieldOpts,
		})
	}
	return out, nil
}

type jiraRawFieldSpec struct {
	Required bool   `json:"required"`
	Name     string `json:"name"`
	FieldID  string `json:"fieldId"`
	Key      string `json:"key"`
	Schema   struct {
		Type string `json:"type"`
	} `json:"schema"`
	AllowedValues []json.RawMessage `json:"allowedValues"`
}

func parseAllowedValues(raw []json.RawMessage, limit int) []JiraAllowedValue {
	var allowed []JiraAllowedValue
	for _, val := range raw {
		if limit > 0 && len(allowed) >= limit {
			break
		}
		var obj struct {
			Name  string `json:"name"`
			Value string `json:"value"`
			ID    string `json:"id"`
		}
		if json.Unmarshal(val, &obj) == nil {
			id := strings.TrimSpace(obj.ID)
			name := strings.TrimSpace(obj.Name)
			if name == "" {
				name = strings.TrimSpace(obj.Value)
			}
			if name == "" {
				name = id
			}
			if name != "" {
				allowed = append(allowed, JiraAllowedValue{ID: id, Name: name})
			}
			continue
		}
		var s string
		if json.Unmarshal(val, &s) == nil {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				allowed = append(allowed, JiraAllowedValue{Name: trimmed})
			}
		}
	}
	return allowed
}

func parseFieldSpec(key string, raw jiraRawFieldSpec) JiraFieldSpec {
	k := strings.TrimSpace(key)
	if k == "" {
		k = strings.TrimSpace(raw.FieldID)
	}
	if k == "" {
		k = strings.TrimSpace(raw.Key)
	}
	name := strings.TrimSpace(raw.Name)
	if name == "" {
		name = k
	}
	return JiraFieldSpec{
		Key:           k,
		Name:          name,
		Required:      raw.Required,
		Type:          strings.TrimSpace(raw.Schema.Type),
		AllowedValues: parseAllowedValues(raw.AllowedValues, maxMetaFieldValues),
	}
}

func formatAllowedValue(av JiraAllowedValue) string {
	if av.ID != "" && av.ID != av.Name {
		return av.ID + ": " + av.Name
	}
	return av.Name
}

// resolveNamedOption matches raw against catalog options by exact ID first, then
// case-insensitive Name. Returns (id, true, nil) on unambiguous match,
// ("", false, nil) when no catalog entry matches (allowing name fallback), or an
// ambiguity error listing all matching "id: name" options.
func resolveNamedOption(fieldLabel, raw string, options []JiraAllowedValue) (string, bool, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(options) == 0 {
		return "", false, nil
	}
	for _, opt := range options {
		if opt.ID != "" && opt.ID == trimmed {
			return opt.ID, true, nil
		}
	}
	var matched []JiraAllowedValue
	for _, opt := range options {
		if opt.ID != "" && strings.EqualFold(opt.Name, trimmed) {
			matched = append(matched, opt)
		}
	}
	switch len(matched) {
	case 0:
		return "", false, nil
	case 1:
		return matched[0].ID, true, nil
	default:
		parts := make([]string, 0, len(matched))
		for _, opt := range matched {
			parts = append(parts, formatAllowedValue(opt))
		}
		return "", false, fmt.Errorf("ambiguous %s %q; specify exact ID (%s)", fieldLabel, trimmed, strings.Join(parts, ", "))
	}
}

func resolveOptionFieldValue(fieldKey string, val any, options []JiraAllowedValue) (any, error) {
	if len(options) == 0 || val == nil {
		return val, nil
	}
	switch typed := val.(type) {
	case string:
		id, ok, err := resolveNamedOption(fieldKey, typed, options)
		if err != nil {
			return nil, err
		}
		if ok {
			return map[string]string{"id": id}, nil
		}
		return val, nil
	case map[string]any:
		if idVal, hasID := typed["id"]; hasID && strings.TrimSpace(fmt.Sprint(idVal)) != "" {
			return val, nil
		}
		if len(typed) != 1 {
			return val, nil
		}
		var candidate string
		if s, ok := typed["name"].(string); ok {
			candidate = s
		} else if s, ok := typed["value"].(string); ok {
			candidate = s
		} else {
			return val, nil
		}
		id, ok, err := resolveNamedOption(fieldKey, candidate, options)
		if err != nil {
			return nil, err
		}
		if ok {
			return map[string]string{"id": id}, nil
		}
		return val, nil
	case []any:
		out := make([]any, len(typed))
		for i, elem := range typed {
			resolved, err := resolveOptionFieldValue(fieldKey, elem, options)
			if err != nil {
				return nil, err
			}
			out[i] = resolved
		}
		return out, nil
	default:
		return val, nil
	}
}

func formatTransitionsHint(transitions []JiraTransition) string {
	if len(transitions) == 0 {
		return "no transitions available for this issue"
	}
	parts := make([]string, 0, len(transitions))
	for _, tr := range transitions {
		entry := fmt.Sprintf("%s (id=%s -> %s)", tr.Name, tr.ID, tr.ToStatus)
		if len(tr.RequiredFields) > 0 {
			reqNames := make([]string, 0, len(tr.RequiredFields))
			for _, f := range tr.RequiredFields {
				if len(f.AllowedValues) > 0 {
					limit := min(len(f.AllowedValues), 6)
					vals := make([]string, 0, limit)
					for _, av := range f.AllowedValues[:limit] {
						vals = append(vals, formatAllowedValue(av))
					}
					reqNames = append(reqNames, fmt.Sprintf("%s [%s]", f.Key, strings.Join(vals, ", ")))
				} else {
					reqNames = append(reqNames, f.Key)
				}
			}
			entry += " [requires: " + strings.Join(reqNames, "; ") + "]"
		}
		parts = append(parts, entry)
	}
	return "available transitions: " + strings.Join(parts, "; ")
}

func (s *Service) transitionIssue(ctx context.Context, c *connection, m Mutation) (IssueMutationResult, error) {
	key, _, err := s.verifyIssueInScope(ctx, c, m.Key)
	if err != nil {
		return IssueMutationResult{}, err
	}
	target := strings.TrimSpace(m.To)
	transitions, err := s.listIssueTransitions(ctx, c, key)
	if err != nil {
		return IssueMutationResult{}, err
	}
	if target == "" {
		return IssueMutationResult{}, fmt.Errorf("target status or transition is required; %s", formatTransitionsHint(transitions))
	}

	var matched []JiraTransition
	// 1. Exact ID match
	for _, tr := range transitions {
		if tr.ID == target {
			matched = []JiraTransition{tr}
			break
		}
	}
	// 2. Exact transition name match (case-insensitive)
	if len(matched) == 0 {
		for _, tr := range transitions {
			if strings.EqualFold(tr.Name, target) {
				matched = append(matched, tr)
			}
		}
	}
	// 3. Exact target status name match (case-insensitive)
	if len(matched) == 0 {
		for _, tr := range transitions {
			if strings.EqualFold(tr.ToStatus, target) {
				matched = append(matched, tr)
			}
		}
	}
	if len(matched) == 0 {
		return IssueMutationResult{}, fmt.Errorf("no transition matching %q for %s; %s", target, key, formatTransitionsHint(transitions))
	}
	if len(matched) > 1 {
		return IssueMutationResult{}, fmt.Errorf("ambiguous transition %q for %s; specify transition ID; %s", target, key, formatTransitionsHint(matched))
	}
	chosen := matched[0]

	payload := map[string]any{
		"transition": map[string]string{"id": chosen.ID},
	}
	fields := make(map[string]any)
	for k, v := range m.Fields {
		trimmedKey := strings.TrimSpace(k)
		if trimmedKey == "" || strings.EqualFold(trimmedKey, "project") {
			return IssueMutationResult{}, errors.New("invalid transition field key")
		}
		resolved, err := resolveOptionFieldValue(trimmedKey, v, chosen.fieldOptions[trimmedKey])
		if err != nil {
			return IssueMutationResult{}, err
		}
		fields[trimmedKey] = resolved
	}
	if res := strings.TrimSpace(m.Resolution); res != "" {
		if len(res) > 128 || strings.IndexFunc(res, unicode.IsControl) >= 0 {
			return IssueMutationResult{}, errors.New("invalid resolution")
		}
		id, ok, err := resolveNamedOption("resolution", res, chosen.fieldOptions["resolution"])
		if err != nil {
			return IssueMutationResult{}, err
		}
		switch {
		case ok:
			fields["resolution"] = map[string]string{"id": id}
		case idPattern.MatchString(res):
			fields["resolution"] = map[string]string{"id": res}
		default:
			fields["resolution"] = map[string]string{"name": res}
		}
	}
	if len(fields) > 0 {
		payload["fields"] = fields
	}
	if comment := strings.TrimSpace(m.Comment); comment != "" {
		payload["update"] = map[string]any{
			"comment": []map[string]any{{"add": map[string]string{"body": comment}}},
		}
	}

	if err := s.requestMethod(ctx, c, http.MethodPost, "/rest/api/2/issue/"+key+"/transitions", nil, payload, nil); err != nil {
		return IssueMutationResult{}, fmt.Errorf("%w (%s)", err, formatTransitionsHint([]JiraTransition{chosen}))
	}

	out := IssueMutationResult{
		Key:             key,
		URL:             c.site() + "/browse/" + key,
		Status:          chosen.ToStatus,
		StatusCategory:  chosen.ToStatusCategory,
		TransitionedVia: chosen.Name,
	}
	if refreshed, err := s.refreshMutationSummary(ctx, c, key, false); err == nil {
		out.Title = refreshed.Title
		out.Status = refreshed.Status
		out.StatusCategory = refreshed.StatusCategory
		out.Resolution = refreshed.Resolution
		out.Assignee = refreshed.Assignee
	}
	return out, nil
}

func (s *Service) refreshMutationSummary(ctx context.Context, c *connection, key string, includeSprints bool) (Item, error) {
	fieldList := []string{"project", "summary", "issuetype", "status", "resolution", "priority", "assignee", "labels", "components", "fixVersions"}
	var fmap jiraFieldMap
	if includeSprints {
		var err error
		fmap, err = s.jiraFields(ctx, c)
		if err != nil {
			return Item{}, err
		}
		fieldList = append(fieldList, fmap.sprintIDs...)
	}
	var issue jiraIssue
	if err := s.request(ctx, c, "/rest/api/2/issue/"+key, url.Values{"fields": {strings.Join(fieldList, ",")}}, nil, &issue); err != nil {
		return Item{}, err
	}
	parsed, err := issue.parse(c, fmap)
	if err != nil {
		return Item{}, err
	}
	return parsed.item, nil
}

func (s *Service) writeComment(ctx context.Context, c *connection, m Mutation) (CommentMutationResult, error) {
	key, _, err := s.verifyIssueInScope(ctx, c, m.Key)
	if err != nil {
		return CommentMutationResult{}, err
	}
	body := strings.TrimSpace(m.Body)
	if body == "" {
		return CommentMutationResult{}, errors.New("comment body is required")
	}
	commentID := strings.TrimSpace(m.CommentID)
	method := http.MethodPost
	route := "/rest/api/2/issue/" + key + "/comment"
	action := "created"
	if commentID != "" {
		if !idPattern.MatchString(commentID) {
			return CommentMutationResult{}, errors.New("invalid commentId: expected numeric comment ID")
		}
		method = http.MethodPut
		route += "/" + commentID
		action = "updated"
	}

	var resp struct {
		ID      string `json:"id"`
		Updated string `json:"updated"`
		Author  struct {
			DisplayName string `json:"displayName"`
		} `json:"author"`
	}
	if err := s.requestMethod(ctx, c, method, route, nil, map[string]string{"body": body}, &resp); err != nil {
		return CommentMutationResult{}, err
	}
	id := strings.TrimSpace(resp.ID)
	if id == "" {
		id = commentID
	}
	return CommentMutationResult{
		Key:       key,
		CommentID: id,
		Action:    action,
		Author:    strings.TrimSpace(resp.Author.DisplayName),
		Updated:   strings.TrimSpace(resp.Updated),
		URL:       c.site() + "/browse/" + key,
	}, nil
}

func validateCustomFields(custom map[string]any) error {
	for k := range custom {
		if !customFieldIDPattern.MatchString(strings.TrimSpace(k)) {
			return fmt.Errorf("invalid customFields key %q: expected customfield_<digits>", k)
		}
	}
	return nil
}

func validateDateYYYYMMDD(raw string) error {
	if len(raw) != 10 {
		return errors.New("invalid dueDate: use YYYY-MM-DD")
	}
	if _, err := time.Parse("2006-01-02", raw); err != nil {
		return errors.New("invalid dueDate: use YYYY-MM-DD")
	}
	return nil
}

func validateStoryPoints(v float64) error {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return errors.New("invalid storyPoints: must be a non-negative finite number")
	}
	return nil
}

func validateNameList(values []string, fieldName string) ([]string, error) {
	if len(values) > maxLinkedItems {
		return nil, fmt.Errorf("too many %s (max %d)", fieldName, maxLinkedItems)
	}
	out := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, v := range values {
		trimmed := strings.TrimSpace(v)
		if trimmed == "" {
			continue
		}
		if len(trimmed) > 128 || strings.IndexFunc(trimmed, unicode.IsControl) >= 0 {
			return nil, fmt.Errorf("invalid %s value", fieldName)
		}
		if _, dup := seen[trimmed]; dup {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	return out, nil
}

func nameObjects(names []string) []map[string]string {
	out := make([]map[string]string, 0, len(names))
	for _, n := range names {
		out = append(out, map[string]string{"name": n})
	}
	return out
}

func (s *Service) searchAssignableUsers(ctx context.Context, c *connection, project, issueKey, query string) ([]JiraUserMeta, error) {
	params := url.Values{"maxResults": {strconv.Itoa(maxMetaUsers)}}
	if issueKey != "" {
		params.Set("issueKey", issueKey)
	} else {
		params.Set("project", project)
	}
	trimmed := strings.TrimSpace(query)
	if c.Edition == cloud {
		params.Set("query", trimmed)
	} else {
		params.Set("username", trimmed)
	}
	var raw []struct {
		AccountID    string `json:"accountId"`
		Name         string `json:"name"`
		Key          string `json:"key"`
		DisplayName  string `json:"displayName"`
		EmailAddress string `json:"emailAddress"`
		Active       *bool  `json:"active"`
	}
	if err := s.request(ctx, c, "/rest/api/2/user/assignable/search", params, nil, &raw); err != nil {
		return nil, err
	}
	out := make([]JiraUserMeta, 0, len(raw))
	for _, u := range raw {
		if u.Active != nil && !*u.Active {
			continue
		}
		id := strings.TrimSpace(u.Name)
		if c.Edition == cloud {
			id = strings.TrimSpace(u.AccountID)
		} else if id == "" {
			id = strings.TrimSpace(u.Key)
		}
		if id == "" {
			continue
		}
		disp := strings.TrimSpace(u.DisplayName)
		if disp == "" {
			disp = id
		}
		out = append(out, JiraUserMeta{
			ID:          id,
			DisplayName: disp,
			Email:       strings.TrimSpace(u.EmailAddress),
		})
	}
	return out, nil
}

func (s *Service) resolveAssigneePayload(ctx context.Context, c *connection, project, issueKey, raw string) (any, error) {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) > 128 || strings.IndexFunc(trimmed, unicode.IsControl) >= 0 {
		return nil, errors.New("invalid assignee")
	}
	switch strings.ToLower(trimmed) {
	case "", "unassigned", "none":
		return nil, nil
	case "me", "self":
		return s.resolveSelfAssignee(ctx, c)
	}

	users, err := s.searchAssignableUsers(ctx, c, project, issueKey, trimmed)
	if err != nil {
		return nil, err
	}
	if len(users) == 0 {
		return nil, fmt.Errorf("no assignable Jira user found matching %q", trimmed)
	}

	var exact []JiraUserMeta
	for _, u := range users {
		if strings.EqualFold(u.ID, trimmed) || (u.Email != "" && strings.EqualFold(u.Email, trimmed)) || strings.EqualFold(u.DisplayName, trimmed) {
			exact = append(exact, u)
		}
	}
	var chosen JiraUserMeta
	switch {
	case len(exact) == 1:
		chosen = exact[0]
	case len(exact) > 1:
		return nil, fmt.Errorf("multiple assignable users match %q: %s", trimmed, formatUserCandidates(exact))
	case len(users) == 1:
		chosen = users[0]
	default:
		return nil, fmt.Errorf("ambiguous assignee %q; specify exact ID or email: %s", trimmed, formatUserCandidates(users))
	}

	if c.Edition == cloud {
		return map[string]any{"accountId": chosen.ID}, nil
	}
	return map[string]any{"name": chosen.ID}, nil
}

func formatUserCandidates(users []JiraUserMeta) string {
	limit := min(len(users), 5)
	parts := make([]string, 0, limit)
	for _, u := range users[:limit] {
		if u.Email != "" {
			parts = append(parts, fmt.Sprintf("%s (%s, id=%s)", u.DisplayName, u.Email, u.ID))
		} else {
			parts = append(parts, fmt.Sprintf("%s (id=%s)", u.DisplayName, u.ID))
		}
	}
	return strings.Join(parts, "; ")
}

func (s *Service) moveIssueToSprint(ctx context.Context, c *connection, key string, sprintID int) error {
	route := fmt.Sprintf("/rest/agile/1.0/sprint/%d/issue", sprintID)
	return s.requestMethod(ctx, c, http.MethodPost, route, nil, map[string]any{"issues": []string{key}}, nil)
}

func (s *Service) moveIssueToBacklog(ctx context.Context, c *connection, key string) error {
	return s.requestMethod(ctx, c, http.MethodPost, "/rest/agile/1.0/backlog/issue", nil, map[string]any{"issues": []string{key}}, nil)
}

func parseSprintIDArg(raw string, allowBacklog bool) (int, bool, error) {
	trimmed := strings.TrimSpace(raw)
	if allowBacklog && (trimmed == "" || strings.EqualFold(trimmed, "backlog") || strings.EqualFold(trimmed, "none")) {
		return 0, true, nil
	}
	if !idPattern.MatchString(trimmed) {
		if allowBacklog {
			return 0, false, errors.New("invalid sprintId: expected positive numeric sprint ID or 'backlog'")
		}
		return 0, false, errors.New("invalid sprintId: expected positive numeric sprint ID")
	}
	n, err := strconv.Atoi(trimmed)
	if err != nil || n <= 0 {
		return 0, false, errors.New("invalid sprintId")
	}
	return n, false, nil
}

func (s *Service) createIssue(ctx context.Context, c *connection, m Mutation) (IssueMutationResult, error) {
	project := strings.ToUpper(strings.TrimSpace(m.Project))
	if !jiraProjectKeyPattern.MatchString(project) || !c.allows(project) {
		return IssueMutationResult{}, errUnavailable
	}
	issueType := strings.TrimSpace(m.IssueType)
	if issueType == "" || len(issueType) > 128 || strings.IndexFunc(issueType, unicode.IsControl) >= 0 {
		return IssueMutationResult{}, errors.New("valid issueType is required")
	}
	var summary string
	if m.Summary != nil {
		summary = strings.TrimSpace(*m.Summary)
	}
	if summary == "" || len(summary) > 255 || strings.IndexFunc(summary, unicode.IsControl) >= 0 {
		return IssueMutationResult{}, errors.New("single-line summary (1-255 chars) is required")
	}
	if err := validateCustomFields(m.CustomFields); err != nil {
		return IssueMutationResult{}, err
	}

	var parentKey, epicKey string
	if m.ParentKey != nil && strings.TrimSpace(*m.ParentKey) != "" {
		verifiedParent, _, err := s.verifyIssueInScope(ctx, c, *m.ParentKey)
		if err != nil {
			return IssueMutationResult{}, err
		}
		parentKey = verifiedParent
	}
	if m.EpicKey != nil && strings.TrimSpace(*m.EpicKey) != "" {
		verifiedEpic, _, err := s.verifyIssueInScope(ctx, c, *m.EpicKey)
		if err != nil {
			return IssueMutationResult{}, err
		}
		epicKey = verifiedEpic
	}
	if parentKey != "" && epicKey != "" && c.Edition == cloud {
		return IssueMutationResult{}, errors.New("provide either parentKey or epicKey on Jira Cloud, not both")
	}

	var sprintID int
	if m.SprintID != nil && strings.TrimSpace(*m.SprintID) != "" {
		id, _, err := parseSprintIDArg(*m.SprintID, false)
		if err != nil {
			return IssueMutationResult{}, err
		}
		sprintID = id
	}

	issueTypeField, resolvedTypeID, resolvedTypeMeta, err := s.resolveIssueTypeField(ctx, c, project, issueType)
	if err != nil {
		return IssueMutationResult{}, err
	}

	fields := map[string]any{
		"project":   map[string]string{"key": project},
		"issuetype": issueTypeField,
		"summary":   summary,
	}
	if len(m.CustomFields) > 0 {
		var createOpts map[string][]JiraAllowedValue
		if resolvedTypeID != "" {
			if opts, err := s.fetchCreateFieldOptions(ctx, c, project, resolvedTypeID); err != nil {
				if errors.Is(err, errRevoked) || errors.Is(err, errCredentials) {
					return IssueMutationResult{}, err
				}
			} else {
				createOpts = opts
			}
		}
		for k, v := range m.CustomFields {
			trimmedKey := strings.TrimSpace(k)
			resolved, err := resolveOptionFieldValue(trimmedKey, v, createOpts[trimmedKey])
			if err != nil {
				return IssueMutationResult{}, err
			}
			fields[trimmedKey] = resolved
		}
	}

	if m.Description != nil && *m.Description != "" {
		fields["description"] = *m.Description
	}
	if m.Priority != nil && strings.TrimSpace(*m.Priority) != "" {
		prio := strings.TrimSpace(*m.Priority)
		if len(prio) > 128 || strings.IndexFunc(prio, unicode.IsControl) >= 0 {
			return IssueMutationResult{}, errors.New("invalid priority")
		}
		prioField, err := s.resolvePriorityField(ctx, c, prio)
		if err != nil {
			return IssueMutationResult{}, err
		}
		fields["priority"] = prioField
	}
	if m.Assignee != nil && strings.TrimSpace(*m.Assignee) != "" {
		assigneeObj, err := s.resolveAssigneePayload(ctx, c, project, "", *m.Assignee)
		if err != nil {
			return IssueMutationResult{}, err
		}
		if assigneeObj != nil {
			fields["assignee"] = assigneeObj
		}
	}
	if m.DueDate != nil && strings.TrimSpace(*m.DueDate) != "" {
		due := strings.TrimSpace(*m.DueDate)
		if err := validateDateYYYYMMDD(due); err != nil {
			return IssueMutationResult{}, err
		}
		fields["duedate"] = due
	}
	if len(m.Labels) > 0 {
		labels, err := validateNameList(m.Labels, "labels")
		if err != nil {
			return IssueMutationResult{}, err
		}
		if len(labels) > 0 {
			fields["labels"] = labels
		}
	}
	if m.Components != nil && len(*m.Components) > 0 {
		comps, err := validateNameList(*m.Components, "components")
		if err != nil {
			return IssueMutationResult{}, err
		}
		if len(comps) > 0 {
			fields["components"] = nameObjects(comps)
		}
	}
	if m.FixVersions != nil && len(*m.FixVersions) > 0 {
		vers, err := validateNameList(*m.FixVersions, "fixVersions")
		if err != nil {
			return IssueMutationResult{}, err
		}
		if len(vers) > 0 {
			fields["fixVersions"] = nameObjects(vers)
		}
	}

	isEpicCreate := strings.EqualFold(issueType, "Epic") || strings.EqualFold(issueType, "Эпик") || strings.TrimSpace(m.EpicName) != ""
	if !isEpicCreate && resolvedTypeMeta != nil {
		isEpicCreate = strings.EqualFold(resolvedTypeMeta.Name, "Epic") || strings.EqualFold(resolvedTypeMeta.Name, "Эпик") || strings.EqualFold(resolvedTypeMeta.UntranslatedName, "Epic")
	}
	needFields := m.StoryPoints != nil || (c.Edition == datacenter && (epicKey != "" || isEpicCreate))
	var fmap jiraFieldMap
	if needFields {
		var err error
		fmap, err = s.jiraFields(ctx, c)
		if err != nil {
			return IssueMutationResult{}, err
		}
	}

	if m.StoryPoints != nil {
		if err := validateStoryPoints(*m.StoryPoints); err != nil {
			return IssueMutationResult{}, err
		}
		if len(fmap.storyPointsIDs) == 0 {
			return IssueMutationResult{}, errors.New("storyPoints custom field was not discovered on this Jira instance")
		}
		fields[fmap.storyPointsIDs[0]] = *m.StoryPoints
	}

	if parentKey != "" {
		fields["parent"] = map[string]string{"key": parentKey}
	}
	if epicKey != "" {
		if c.Edition == cloud {
			fields["parent"] = map[string]string{"key": epicKey}
		} else {
			if len(fmap.epicLinkIDs) == 0 {
				return IssueMutationResult{}, errors.New("epic link custom field was not discovered on this Jira Data Center instance")
			}
			fields[fmap.epicLinkIDs[0]] = epicKey
		}
	}
	if c.Edition == datacenter && isEpicCreate && len(fmap.epicNameIDs) > 0 {
		epicNameField := fmap.epicNameIDs[0]
		if _, exists := fields[epicNameField]; !exists {
			epicName := strings.TrimSpace(m.EpicName)
			if epicName == "" {
				epicName = summary
			}
			fields[epicNameField] = epicName
		}
	}

	var created struct {
		ID  string `json:"id"`
		Key string `json:"key"`
	}
	if err := s.requestMethod(ctx, c, http.MethodPost, "/rest/api/2/issue", nil, map[string]any{"fields": fields}, &created); err != nil {
		return IssueMutationResult{}, err
	}
	createdKey := strings.ToUpper(strings.TrimSpace(created.Key))
	if domain.JiraProjectKey(createdKey) == "" {
		return IssueMutationResult{}, errMalformed
	}

	out := IssueMutationResult{
		ID:        strings.TrimSpace(created.ID),
		Key:       createdKey,
		URL:       c.site() + "/browse/" + createdKey,
		Title:     summary,
		IssueType: issueType,
	}
	if sprintID > 0 {
		if err := s.moveIssueToSprint(ctx, c, createdKey, sprintID); err != nil {
			out.SprintWarning = fmt.Sprintf("issue %s was created, but moving to sprint %d failed: %v", createdKey, sprintID, err)
		}
	}
	if refreshed, err := s.refreshMutationSummary(ctx, c, createdKey, sprintID > 0); err == nil {
		out.Title = refreshed.Title
		out.IssueType = refreshed.IssueType
		out.Status = refreshed.Status
		out.StatusCategory = refreshed.StatusCategory
		out.Priority = refreshed.Priority
		out.Assignee = refreshed.Assignee
		out.Labels = refreshed.Labels
		out.Components = refreshed.Components
		out.FixVersions = refreshed.FixVersions
		out.Sprints = refreshed.Sprints
	}
	return out, nil
}

func (s *Service) updateIssue(ctx context.Context, c *connection, m Mutation) (IssueMutationResult, error) {
	key, existingFields, err := s.verifyIssueInScope(ctx, c, m.Key)
	if err != nil {
		return IssueMutationResult{}, err
	}
	if err := validateCustomFields(m.CustomFields); err != nil {
		return IssueMutationResult{}, err
	}

	fields := make(map[string]any)
	update := make(map[string]any)
	if len(m.CustomFields) > 0 {
		var editOpts map[string][]JiraAllowedValue
		if opts, err := s.fetchEditFieldOptions(ctx, c, key); err != nil {
			if errors.Is(err, errRevoked) || errors.Is(err, errCredentials) {
				return IssueMutationResult{}, err
			}
		} else {
			editOpts = opts
		}
		for k, v := range m.CustomFields {
			trimmedKey := strings.TrimSpace(k)
			resolved, err := resolveOptionFieldValue(trimmedKey, v, editOpts[trimmedKey])
			if err != nil {
				return IssueMutationResult{}, err
			}
			fields[trimmedKey] = resolved
		}
	}

	if m.Summary != nil {
		summary := strings.TrimSpace(*m.Summary)
		if summary == "" || len(summary) > 255 || strings.IndexFunc(summary, unicode.IsControl) >= 0 {
			return IssueMutationResult{}, errors.New("summary must be a single line (1-255 chars)")
		}
		fields["summary"] = summary
	}
	if m.Description != nil {
		fields["description"] = *m.Description
	}
	if m.Priority != nil {
		prio := strings.TrimSpace(*m.Priority)
		if prio == "" || len(prio) > 128 || strings.IndexFunc(prio, unicode.IsControl) >= 0 {
			return IssueMutationResult{}, errors.New("invalid priority")
		}
		prioField, err := s.resolvePriorityField(ctx, c, prio)
		if err != nil {
			return IssueMutationResult{}, err
		}
		fields["priority"] = prioField
	}
	if m.Assignee != nil {
		assigneeObj, err := s.resolveAssigneePayload(ctx, c, existingFields.Project.Key, key, *m.Assignee)
		if err != nil {
			return IssueMutationResult{}, err
		}
		fields["assignee"] = assigneeObj
	}
	if m.DueDate != nil {
		due := strings.TrimSpace(*m.DueDate)
		if due == "" {
			fields["duedate"] = nil
		} else {
			if err := validateDateYYYYMMDD(due); err != nil {
				return IssueMutationResult{}, err
			}
			fields["duedate"] = due
		}
	}
	if m.Components != nil {
		comps, err := validateNameList(*m.Components, "components")
		if err != nil {
			return IssueMutationResult{}, err
		}
		fields["components"] = nameObjects(comps)
	}
	if m.FixVersions != nil {
		vers, err := validateNameList(*m.FixVersions, "fixVersions")
		if err != nil {
			return IssueMutationResult{}, err
		}
		fields["fixVersions"] = nameObjects(vers)
	}

	if len(m.AddLabels) > 0 || len(m.RemoveLabels) > 0 {
		addLbls, err := validateNameList(m.AddLabels, "addLabels")
		if err != nil {
			return IssueMutationResult{}, err
		}
		remLbls, err := validateNameList(m.RemoveLabels, "removeLabels")
		if err != nil {
			return IssueMutationResult{}, err
		}
		ops := make([]map[string]string, 0, len(addLbls)+len(remLbls))
		for _, l := range addLbls {
			ops = append(ops, map[string]string{"add": l})
		}
		for _, l := range remLbls {
			ops = append(ops, map[string]string{"remove": l})
		}
		if len(ops) > 0 {
			update["labels"] = ops
		}
	}

	needFields := m.StoryPoints != nil || (c.Edition == datacenter && m.EpicKey != nil)
	var fmap jiraFieldMap
	if needFields {
		fmap, err = s.jiraFields(ctx, c)
		if err != nil {
			return IssueMutationResult{}, err
		}
	}
	if m.StoryPoints != nil {
		if err := validateStoryPoints(*m.StoryPoints); err != nil {
			return IssueMutationResult{}, err
		}
		if len(fmap.storyPointsIDs) == 0 {
			return IssueMutationResult{}, errors.New("storyPoints custom field was not discovered on this Jira instance")
		}
		fields[fmap.storyPointsIDs[0]] = *m.StoryPoints
	}
	if m.ParentKey != nil && m.EpicKey != nil && c.Edition == cloud {
		return IssueMutationResult{}, errors.New("provide either parentKey or epicKey on Jira Cloud, not both")
	}
	if m.ParentKey != nil {
		pk := strings.TrimSpace(*m.ParentKey)
		if pk == "" {
			fields["parent"] = nil
		} else {
			verifiedParent, _, err := s.verifyIssueInScope(ctx, c, pk)
			if err != nil {
				return IssueMutationResult{}, err
			}
			fields["parent"] = map[string]string{"key": verifiedParent}
		}
	}
	if m.EpicKey != nil {
		ek := strings.TrimSpace(*m.EpicKey)
		if ek != "" {
			verifiedEpic, _, err := s.verifyIssueInScope(ctx, c, ek)
			if err != nil {
				return IssueMutationResult{}, err
			}
			ek = verifiedEpic
		}
		if c.Edition == cloud {
			if ek == "" {
				fields["parent"] = nil
			} else {
				fields["parent"] = map[string]string{"key": ek}
			}
		} else {
			if len(fmap.epicLinkIDs) == 0 {
				return IssueMutationResult{}, errors.New("epic link custom field was not discovered on this Jira Data Center instance")
			}
			if ek == "" {
				fields[fmap.epicLinkIDs[0]] = nil
			} else {
				fields[fmap.epicLinkIDs[0]] = ek
			}
		}
	}

	var (
		hasSprintMove bool
		sprintID      int
		toBacklog     bool
	)
	if m.SprintID != nil {
		id, backlog, err := parseSprintIDArg(*m.SprintID, true)
		if err != nil {
			return IssueMutationResult{}, err
		}
		hasSprintMove = true
		sprintID = id
		toBacklog = backlog
	}

	hasFieldUpdate := len(fields) > 0 || len(update) > 0
	if !hasFieldUpdate && !hasSprintMove {
		return IssueMutationResult{}, errors.New("provide at least one field or sprintId to update")
	}

	if hasFieldUpdate {
		payload := make(map[string]any, 2)
		if len(fields) > 0 {
			payload["fields"] = fields
		}
		if len(update) > 0 {
			payload["update"] = update
		}
		if err := s.requestMethod(ctx, c, http.MethodPut, "/rest/api/2/issue/"+key, nil, payload, nil); err != nil {
			return IssueMutationResult{}, err
		}
	}

	var sprintWarn string
	if hasSprintMove {
		var sprintErr error
		if toBacklog {
			sprintErr = s.moveIssueToBacklog(ctx, c, key)
		} else {
			sprintErr = s.moveIssueToSprint(ctx, c, key, sprintID)
		}
		if sprintErr != nil {
			if !hasFieldUpdate {
				return IssueMutationResult{}, sprintErr
			}
			sprintWarn = fmt.Sprintf("issue %s fields were updated, but sprint move failed: %v", key, sprintErr)
		}
	}

	out := IssueMutationResult{
		Key:           key,
		URL:           c.site() + "/browse/" + key,
		SprintWarning: sprintWarn,
	}
	if refreshed, err := s.refreshMutationSummary(ctx, c, key, hasSprintMove); err == nil {
		out.Title = refreshed.Title
		out.IssueType = refreshed.IssueType
		out.Status = refreshed.Status
		out.StatusCategory = refreshed.StatusCategory
		out.Priority = refreshed.Priority
		out.Assignee = refreshed.Assignee
		out.Labels = refreshed.Labels
		out.Components = refreshed.Components
		out.FixVersions = refreshed.FixVersions
		out.Sprints = refreshed.Sprints
	}
	return out, nil
}

func (s *Service) listLinkTypes(ctx context.Context, c *connection) ([]JiraLinkTypeMeta, error) {
	var resp struct {
		IssueLinkTypes []struct {
			ID      string `json:"id"`
			Name    string `json:"name"`
			Inward  string `json:"inward"`
			Outward string `json:"outward"`
		} `json:"issueLinkTypes"`
	}
	if err := s.request(ctx, c, "/rest/api/2/issueLinkType", nil, nil, &resp); err != nil {
		return nil, err
	}
	out := make([]JiraLinkTypeMeta, 0, len(resp.IssueLinkTypes))
	for _, lt := range resp.IssueLinkTypes {
		name := strings.TrimSpace(lt.Name)
		if name == "" {
			continue
		}
		out = append(out, JiraLinkTypeMeta{
			ID:      strings.TrimSpace(lt.ID),
			Name:    name,
			Outward: strings.TrimSpace(lt.Outward),
			Inward:  strings.TrimSpace(lt.Inward),
		})
	}
	return out, nil
}

func (s *Service) manageLinks(ctx context.Context, c *connection, m Mutation) (LinkMutationResult, error) {
	action := strings.ToLower(strings.TrimSpace(m.Action))
	key, _, err := s.verifyIssueInScope(ctx, c, m.Key)
	if err != nil {
		return LinkMutationResult{}, err
	}

	switch action {
	case "link":
		targetKey, _, err := s.verifyIssueInScope(ctx, c, m.TargetKey)
		if err != nil {
			return LinkMutationResult{}, err
		}
		if key == targetKey {
			return LinkMutationResult{}, errors.New("cannot link an issue to itself")
		}
		rawType := strings.TrimSpace(m.LinkType)
		if rawType == "" {
			return LinkMutationResult{}, errors.New("linkType is required for action='link'")
		}
		linkTypes, err := s.listLinkTypes(ctx, c)
		if err != nil {
			return LinkMutationResult{}, err
		}
		var (
			matched  []JiraLinkTypeMeta
			isInward bool
		)
		for _, lt := range linkTypes {
			if lt.ID != "" && lt.ID == rawType {
				matched = []JiraLinkTypeMeta{lt}
				break
			}
		}
		if len(matched) == 0 {
			for _, lt := range linkTypes {
				if strings.EqualFold(lt.Name, rawType) || strings.EqualFold(lt.Outward, rawType) {
					matched = append(matched, lt)
				}
			}
		}
		if len(matched) == 0 {
			for _, lt := range linkTypes {
				if strings.EqualFold(lt.Inward, rawType) {
					matched = append(matched, lt)
					isInward = true
				}
			}
		}
		if len(matched) == 0 {
			return LinkMutationResult{}, fmt.Errorf("unknown linkType %q; available: %s", rawType, formatLinkTypesHint(linkTypes))
		}
		if len(matched) > 1 {
			return LinkMutationResult{}, fmt.Errorf("ambiguous linkType %q; specify exact ID (%s)", rawType, formatLinkTypesHint(matched))
		}
		chosenLink := matched[0]
		// In Jira REST API POST /rest/api/2/issueLink, inwardIssue performs the
		// outward relation on outwardIssue (e.g. inwardIssue "blocks" outwardIssue).
		inwardKey, outwardKey := key, targetKey
		if isInward {
			inwardKey, outwardKey = targetKey, key
		}
		typeObj := map[string]string{"name": chosenLink.Name}
		if chosenLink.ID != "" {
			typeObj = map[string]string{"id": chosenLink.ID}
		}
		payload := map[string]any{
			"type":         typeObj,
			"inwardIssue":  map[string]string{"key": inwardKey},
			"outwardIssue": map[string]string{"key": outwardKey},
		}
		if err := s.requestMethod(ctx, c, http.MethodPost, "/rest/api/2/issueLink", nil, payload, nil); err != nil {
			return LinkMutationResult{}, err
		}
		return LinkMutationResult{
			Action:    "link",
			Key:       key,
			TargetKey: targetKey,
			LinkType:  chosenLink.Name,
		}, nil

	case "unlink":
		linkID := strings.TrimSpace(m.LinkID)
		if !idPattern.MatchString(linkID) {
			return LinkMutationResult{}, errors.New("numeric linkId from jira_get_issue is required for action='unlink'")
		}
		// Verify that linkId belongs to key and connects only in-scope issues.
		item, err := s.getIssue(ctx, c, key, true, false)
		if err != nil {
			return LinkMutationResult{}, err
		}
		var targetKey string
		found := false
		for _, lnk := range item.Links {
			if lnk.ID == linkID {
				found = true
				targetKey = lnk.Key
				break
			}
		}
		if !found {
			return LinkMutationResult{}, errUnavailable
		}
		if err := s.requestMethod(ctx, c, http.MethodDelete, "/rest/api/2/issueLink/"+linkID, nil, nil, nil); err != nil {
			return LinkMutationResult{}, err
		}
		return LinkMutationResult{
			Action:    "unlink",
			Key:       key,
			TargetKey: targetKey,
			LinkID:    linkID,
		}, nil

	default:
		return LinkMutationResult{}, errors.New("action must be 'link' or 'unlink'")
	}
}

func (s *Service) getProjectMeta(ctx context.Context, c *connection, m Mutation) (JiraProjectMeta, error) {
	project := strings.ToUpper(strings.TrimSpace(m.Project))
	if !jiraProjectKeyPattern.MatchString(project) || !c.allows(project) {
		return JiraProjectMeta{}, errUnavailable
	}

	meta := JiraProjectMeta{Project: project}

	issueTypes, createFields, err := s.fetchCreateMeta(ctx, c, project, strings.TrimSpace(m.IssueType))
	if err != nil {
		return JiraProjectMeta{}, err
	}
	meta.IssueTypes = issueTypes
	meta.CreateFields = createFields

	if priorities, err := s.listPriorities(ctx, c); err != nil {
		if errors.Is(err, errRevoked) || errors.Is(err, errCredentials) {
			return JiraProjectMeta{}, err
		}
	} else {
		meta.Priorities = priorities
	}

	var components []struct {
		Name string `json:"name"`
	}
	if err := s.request(ctx, c, "/rest/api/2/project/"+url.PathEscape(project)+"/components", nil, nil, &components); err != nil {
		if errors.Is(err, errRevoked) || errors.Is(err, errCredentials) {
			return JiraProjectMeta{}, err
		}
	} else {
		for _, comp := range components {
			if len(meta.Components) >= maxMetaItems {
				break
			}
			if name := strings.TrimSpace(comp.Name); name != "" {
				meta.Components = append(meta.Components, name)
			}
		}
	}

	var versions []struct {
		Name     string `json:"name"`
		Released bool   `json:"released"`
		Archived bool   `json:"archived"`
	}
	if err := s.request(ctx, c, "/rest/api/2/project/"+url.PathEscape(project)+"/versions", nil, nil, &versions); err != nil {
		if errors.Is(err, errRevoked) || errors.Is(err, errCredentials) {
			return JiraProjectMeta{}, err
		}
	} else {
		vQuery := strings.ToLower(strings.TrimSpace(m.VersionQuery))
		for _, v := range versions {
			if v.Released || v.Archived {
				continue
			}
			name := strings.TrimSpace(v.Name)
			if name == "" {
				continue
			}
			if vQuery != "" && !strings.Contains(strings.ToLower(name), vQuery) {
				continue
			}
			if len(meta.Versions) >= maxMetaItems {
				meta.VersionsTruncated = true
				break
			}
			meta.Versions = append(meta.Versions, name)
		}
	}

	if m.IncludeLinkTypes {
		linkTypes, err := s.listLinkTypes(ctx, c)
		if err != nil {
			if errors.Is(err, errRevoked) || errors.Is(err, errCredentials) {
				return JiraProjectMeta{}, err
			}
		} else {
			meta.LinkTypes = linkTypes
		}
	}

	if strings.TrimSpace(m.UserQuery) != "" {
		users, err := s.searchAssignableUsers(ctx, c, project, "", m.UserQuery)
		if err != nil {
			return JiraProjectMeta{}, err
		}
		meta.Users = users
	}

	if m.IncludeSprints {
		sprints, truncated, err := s.listProjectSprints(ctx, c, project, strings.TrimSpace(m.BoardQuery))
		if err != nil {
			if errors.Is(err, errRevoked) || errors.Is(err, errCredentials) {
				return JiraProjectMeta{}, err
			}
		} else {
			meta.Sprints = sprints
			meta.SprintsTruncated = truncated
		}
	}

	return meta, nil
}

func (s *Service) fetchCreateMeta(ctx context.Context, c *connection, project, requestedType string) ([]JiraIssueTypeMeta, []JiraFieldSpec, error) {
	// Jira Cloud and Jira Data Center 9+ support paginated per-project createmeta.
	var modern struct {
		Values     []jiraCreateMetaType `json:"values"`
		IssueTypes []jiraCreateMetaType `json:"issueTypes"`
	}
	err := s.request(ctx, c, "/rest/api/2/issue/createmeta/"+url.PathEscape(project)+"/issuetypes", url.Values{"maxResults": {"50"}}, nil, &modern)
	if err == nil {
		rawTypes := modern.Values
		if len(rawTypes) == 0 {
			rawTypes = modern.IssueTypes
		}
		types := make([]JiraIssueTypeMeta, 0, len(rawTypes))
		var matchedID string
		for _, it := range rawTypes {
			id := strings.TrimSpace(it.ID)
			name := strings.TrimSpace(it.Name)
			if id == "" || name == "" {
				continue
			}
			types = append(types, JiraIssueTypeMeta{ID: id, Name: name, Subtask: it.Subtask})
			if requestedType != "" && matchedID == "" {
				if id == requestedType || strings.EqualFold(name, requestedType) || (it.UntranslatedName != "" && strings.EqualFold(it.UntranslatedName, requestedType)) {
					matchedID = id
				}
			}
		}
		if requestedType == "" {
			return types, nil, nil
		}
		if matchedID == "" {
			return types, nil, fmt.Errorf("issueType %q not found in project %s", requestedType, project)
		}
		if !idPattern.MatchString(matchedID) {
			return types, nil, errMalformed
		}
		var fieldsResp struct {
			Values []jiraRawFieldSpec `json:"values"`
			Fields []jiraRawFieldSpec `json:"fields"`
		}
		if err := s.request(ctx, c, "/rest/api/2/issue/createmeta/"+url.PathEscape(project)+"/issuetypes/"+url.PathEscape(matchedID), url.Values{"maxResults": {"100"}}, nil, &fieldsResp); err != nil {
			return types, nil, err
		}
		rawFields := fieldsResp.Values
		if len(rawFields) == 0 {
			rawFields = fieldsResp.Fields
		}
		specs := make([]JiraFieldSpec, 0, len(rawFields))
		for _, rf := range rawFields {
			spec := parseFieldSpec("", rf)
			if spec.Key != "" {
				specs = append(specs, spec)
			}
		}
		sortFieldSpecs(specs)
		if len(specs) > maxMetaItems {
			specs = specs[:maxMetaItems]
		}
		return types, specs, nil
	}

	// Fallback for Jira Data Center 8.x when the DC 9+ endpoint returns 404.
	if !errors.Is(err, errUnavailable) {
		return nil, nil, err
	}
	var legacy struct {
		Projects []struct {
			Key        string `json:"key"`
			IssueTypes []struct {
				jiraCreateMetaType
				Fields map[string]jiraRawFieldSpec `json:"fields"`
			} `json:"issuetypes"`
		} `json:"projects"`
	}
	params := url.Values{"projectKeys": {project}}
	if requestedType != "" {
		params.Set("expand", "projects.issuetypes.fields")
	}
	if err := s.request(ctx, c, "/rest/api/2/issue/createmeta", params, nil, &legacy); err != nil {
		return nil, nil, err
	}
	if len(legacy.Projects) == 0 {
		return nil, nil, errUnavailable
	}
	var types []JiraIssueTypeMeta
	var specs []JiraFieldSpec
	foundType := false
	for _, it := range legacy.Projects[0].IssueTypes {
		id := strings.TrimSpace(it.ID)
		name := strings.TrimSpace(it.Name)
		if id == "" || name == "" {
			continue
		}
		types = append(types, JiraIssueTypeMeta{ID: id, Name: name, Subtask: it.Subtask})
		if requestedType != "" && !foundType {
			if id == requestedType || strings.EqualFold(name, requestedType) || (it.UntranslatedName != "" && strings.EqualFold(it.UntranslatedName, requestedType)) {
				foundType = true
				for fkey, rf := range it.Fields {
					spec := parseFieldSpec(fkey, rf)
					if spec.Key != "" {
						specs = append(specs, spec)
					}
				}
			}
		}
	}
	if requestedType != "" && !foundType {
		return types, nil, fmt.Errorf("issueType %q not found in project %s", requestedType, project)
	}
	sortFieldSpecs(specs)
	if len(specs) > maxMetaItems {
		specs = specs[:maxMetaItems]
	}
	return types, specs, nil
}

type jiraCreateMetaType struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	UntranslatedName string `json:"untranslatedName"`
	Subtask          bool   `json:"subtask"`
}

func formatLinkTypesHint(types []JiraLinkTypeMeta) string {
	parts := make([]string, 0, len(types))
	for _, lt := range types {
		if lt.ID != "" {
			parts = append(parts, fmt.Sprintf("%s: %s (%s / %s)", lt.ID, lt.Name, lt.Outward, lt.Inward))
		} else {
			parts = append(parts, fmt.Sprintf("%s (%s / %s)", lt.Name, lt.Outward, lt.Inward))
		}
	}
	return strings.Join(parts, "; ")
}

func (s *Service) listPriorities(ctx context.Context, c *connection) ([]JiraAllowedValue, error) {
	c.metaMu.Lock()
	if c.prioritiesReady {
		cached := slices.Clone(c.priorities)
		c.metaMu.Unlock()
		return cached, nil
	}
	c.metaMu.Unlock()

	var raw []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if err := s.request(ctx, c, "/rest/api/2/priority", nil, nil, &raw); err != nil {
		return nil, err
	}
	out := make([]JiraAllowedValue, 0, len(raw))
	for _, p := range raw {
		id := strings.TrimSpace(p.ID)
		name := strings.TrimSpace(p.Name)
		if name == "" {
			name = id
		}
		if name != "" {
			out = append(out, JiraAllowedValue{ID: id, Name: name})
		}
	}
	c.metaMu.Lock()
	if !c.prioritiesReady {
		c.priorities = slices.Clone(out)
		c.prioritiesReady = true
	}
	c.metaMu.Unlock()
	return out, nil
}

func (s *Service) resolvePriorityField(ctx context.Context, c *connection, prio string) (map[string]string, error) {
	if idPattern.MatchString(prio) {
		return map[string]string{"id": prio}, nil
	}
	priorities, err := s.listPriorities(ctx, c)
	if err != nil {
		if errors.Is(err, errRevoked) || errors.Is(err, errCredentials) {
			return nil, err
		}
		return map[string]string{"name": prio}, nil
	}
	if id, ok, err := resolveNamedOption("priority", prio, priorities); err != nil {
		return nil, err
	} else if ok {
		return map[string]string{"id": id}, nil
	}
	return map[string]string{"name": prio}, nil
}

func (s *Service) listProjectIssueTypes(ctx context.Context, c *connection, project string) ([]jiraCreateMetaType, error) {
	c.metaMu.Lock()
	if cached, ok := c.issueTypes[project]; ok {
		cp := slices.Clone(cached)
		c.metaMu.Unlock()
		return cp, nil
	}
	c.metaMu.Unlock()

	var modern struct {
		Values     []jiraCreateMetaType `json:"values"`
		IssueTypes []jiraCreateMetaType `json:"issueTypes"`
	}
	err := s.request(ctx, c, "/rest/api/2/issue/createmeta/"+url.PathEscape(project)+"/issuetypes", url.Values{"maxResults": {"50"}}, nil, &modern)
	var rawTypes []jiraCreateMetaType
	switch {
	case err == nil:
		rawTypes = modern.Values
		if len(rawTypes) == 0 {
			rawTypes = modern.IssueTypes
		}
	case errors.Is(err, errUnavailable):
		var legacy struct {
			Projects []struct {
				IssueTypes []jiraCreateMetaType `json:"issuetypes"`
			} `json:"projects"`
		}
		if err := s.request(ctx, c, "/rest/api/2/issue/createmeta", url.Values{"projectKeys": {project}}, nil, &legacy); err != nil {
			return nil, err
		}
		if len(legacy.Projects) > 0 {
			rawTypes = legacy.Projects[0].IssueTypes
		}
	default:
		return nil, err
	}

	out := make([]jiraCreateMetaType, 0, len(rawTypes))
	for _, it := range rawTypes {
		id := strings.TrimSpace(it.ID)
		name := strings.TrimSpace(it.Name)
		if id == "" || name == "" {
			continue
		}
		out = append(out, jiraCreateMetaType{
			ID:               id,
			Name:             name,
			UntranslatedName: strings.TrimSpace(it.UntranslatedName),
			Subtask:          it.Subtask,
		})
	}
	c.metaMu.Lock()
	if c.issueTypes == nil {
		c.issueTypes = make(map[string][]jiraCreateMetaType)
	}
	c.issueTypes[project] = slices.Clone(out)
	c.metaMu.Unlock()
	return out, nil
}

func (s *Service) resolveIssueTypeField(ctx context.Context, c *connection, project, raw string) (map[string]string, string, *jiraCreateMetaType, error) {
	types, err := s.listProjectIssueTypes(ctx, c, project)
	if err != nil {
		if errors.Is(err, errRevoked) || errors.Is(err, errCredentials) {
			return nil, "", nil, err
		}
		if idPattern.MatchString(raw) {
			return map[string]string{"id": raw}, raw, nil, nil
		}
		return map[string]string{"name": raw}, "", nil, nil
	}

	// 1. Exact ID match.
	for i := range types {
		if types[i].ID == raw {
			cp := types[i]
			return map[string]string{"id": cp.ID}, cp.ID, &cp, nil
		}
	}
	// 2. Case-insensitive Name or UntranslatedName match.
	var matched []jiraCreateMetaType
	for _, it := range types {
		if strings.EqualFold(it.Name, raw) || (it.UntranslatedName != "" && strings.EqualFold(it.UntranslatedName, raw)) {
			matched = append(matched, it)
		}
	}
	switch len(matched) {
	case 1:
		cp := matched[0]
		return map[string]string{"id": cp.ID}, cp.ID, &cp, nil
	case 0:
		if idPattern.MatchString(raw) {
			return map[string]string{"id": raw}, raw, nil, nil
		}
		return map[string]string{"name": raw}, "", nil, nil
	default:
		parts := make([]string, 0, len(matched))
		for _, it := range matched {
			parts = append(parts, it.ID+": "+it.Name)
		}
		return nil, "", nil, fmt.Errorf("ambiguous issueType %q; specify exact ID (%s)", raw, strings.Join(parts, ", "))
	}
}

func (s *Service) fetchCreateFieldOptions(ctx context.Context, c *connection, project, issueTypeID string) (map[string][]JiraAllowedValue, error) {
	if !idPattern.MatchString(issueTypeID) {
		return nil, nil
	}
	var fieldsResp struct {
		Values []jiraRawFieldSpec `json:"values"`
		Fields []jiraRawFieldSpec `json:"fields"`
	}
	err := s.request(ctx, c, "/rest/api/2/issue/createmeta/"+url.PathEscape(project)+"/issuetypes/"+url.PathEscape(issueTypeID), url.Values{"maxResults": {"100"}}, nil, &fieldsResp)
	if err == nil {
		rawFields := fieldsResp.Values
		if len(rawFields) == 0 {
			rawFields = fieldsResp.Fields
		}
		out := make(map[string][]JiraAllowedValue)
		for _, rf := range rawFields {
			key := strings.TrimSpace(rf.FieldID)
			if key == "" {
				key = strings.TrimSpace(rf.Key)
			}
			if key == "" {
				continue
			}
			if opts := parseAllowedValues(rf.AllowedValues, 0); len(opts) > 0 {
				out[key] = opts
			}
		}
		return out, nil
	}
	if !errors.Is(err, errUnavailable) {
		return nil, err
	}
	var legacy struct {
		Projects []struct {
			IssueTypes []struct {
				ID     string                      `json:"id"`
				Fields map[string]jiraRawFieldSpec `json:"fields"`
			} `json:"issuetypes"`
		} `json:"projects"`
	}
	if err := s.request(ctx, c, "/rest/api/2/issue/createmeta", url.Values{"projectKeys": {project}, "expand": {"projects.issuetypes.fields"}}, nil, &legacy); err != nil {
		return nil, err
	}
	out := make(map[string][]JiraAllowedValue)
	if len(legacy.Projects) > 0 {
		for _, it := range legacy.Projects[0].IssueTypes {
			if strings.TrimSpace(it.ID) != issueTypeID {
				continue
			}
			for fkey, rf := range it.Fields {
				if opts := parseAllowedValues(rf.AllowedValues, 0); len(opts) > 0 {
					out[strings.TrimSpace(fkey)] = opts
				}
			}
		}
	}
	return out, nil
}

func (s *Service) fetchEditFieldOptions(ctx context.Context, c *connection, key string) (map[string][]JiraAllowedValue, error) {
	var resp struct {
		Fields map[string]jiraRawFieldSpec `json:"fields"`
	}
	if err := s.request(ctx, c, "/rest/api/2/issue/"+key+"/editmeta", nil, nil, &resp); err != nil {
		return nil, err
	}
	out := make(map[string][]JiraAllowedValue)
	for fkey, rf := range resp.Fields {
		if opts := parseAllowedValues(rf.AllowedValues, 0); len(opts) > 0 {
			out[strings.TrimSpace(fkey)] = opts
		}
	}
	return out, nil
}

func sortFieldSpecs(specs []JiraFieldSpec) {
	slices.SortFunc(specs, func(a, b JiraFieldSpec) int {
		if a.Required != b.Required {
			if a.Required {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.Key, b.Key)
	})
}

func (s *Service) listProjectSprints(ctx context.Context, c *connection, project, boardQuery string) ([]SprintRef, bool, error) {
	params := url.Values{
		"projectKeyOrId": {project},
		"type":           {"scrum"},
		"maxResults":     {"25"},
	}
	if boardQuery != "" {
		params.Set("name", boardQuery)
	}
	var boardsResp struct {
		Values []struct {
			ID   int    `json:"id"`
			Name string `json:"name"`
		} `json:"values"`
		IsLast bool `json:"isLast"`
	}
	if err := s.request(ctx, c, "/rest/agile/1.0/board", params, nil, &boardsResp); err != nil {
		return nil, false, err
	}
	truncated := !boardsResp.IsLast
	boards := boardsResp.Values
	if len(boards) > maxMetaBoards {
		boards = boards[:maxMetaBoards]
		truncated = true
	}

	seen := make(map[int]struct{})
	var out []SprintRef
	for _, b := range boards {
		if b.ID <= 0 {
			continue
		}
		var sprintResp struct {
			Values []struct {
				ID        int    `json:"id"`
				Name      string `json:"name"`
				State     string `json:"state"`
				StartDate string `json:"startDate"`
				EndDate   string `json:"endDate"`
			} `json:"values"`
			IsLast bool `json:"isLast"`
		}
		route := fmt.Sprintf("/rest/agile/1.0/board/%d/sprint", b.ID)
		err := s.request(ctx, c, route, url.Values{"state": {"active,future"}, "maxResults": {"20"}}, nil, &sprintResp)
		if err != nil {
			if errors.Is(err, errRevoked) || errors.Is(err, errCredentials) {
				return nil, false, err
			}
			continue
		}
		if !sprintResp.IsLast {
			truncated = true
		}
		for _, sp := range sprintResp.Values {
			if sp.ID <= 0 || strings.TrimSpace(sp.Name) == "" {
				continue
			}
			if _, dup := seen[sp.ID]; dup {
				continue
			}
			if len(out) >= maxMetaSprints {
				truncated = true
				break
			}
			seen[sp.ID] = struct{}{}
			out = append(out, SprintRef{
				ID:        sp.ID,
				Name:      strings.TrimSpace(sp.Name),
				State:     strings.ToLower(strings.TrimSpace(sp.State)),
				BoardID:   b.ID,
				BoardName: strings.TrimSpace(b.Name),
				StartDate: strings.TrimSpace(sp.StartDate),
				EndDate:   strings.TrimSpace(sp.EndDate),
			})
		}
		if len(out) >= maxMetaSprints {
			break
		}
	}
	stateRank := func(state string) int {
		if state == "active" {
			return 0
		}
		return 1
	}
	slices.SortFunc(out, func(a, b SprintRef) int {
		if r := cmp.Compare(stateRank(a.State), stateRank(b.State)); r != 0 {
			return r
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return out, truncated, nil
}
