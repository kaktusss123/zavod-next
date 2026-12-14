package pi

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

const askV2WireVersion = 1

type askV2WireItem struct {
	V            int      `json:"v"`
	Kind         string   `json:"kind"`
	Label        string   `json:"label"`
	Desc         string   `json:"desc"`
	Preview      string   `json:"preview"`
	Rec          bool     `json:"rec"`
	Q            *int     `json:"q"`
	QID          string   `json:"qid"`
	InvocationID string   `json:"invocationId"`
	I            *int     `json:"i"`
	N            *int     `json:"n"`
	Header       string   `json:"header"`
	Multi        bool     `json:"multi"`
	Checked      []string `json:"checked"`
}

type askV2Option struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

type askV2Select struct {
	title             string
	header            string
	invocationID      string
	qid               string
	multi             bool
	isReview          bool
	options           []askV2Option
	optionWireByLabel map[string]string
	otherWire         string
	doneWire          string
	submitWire        string
}

type askV2Step struct {
	method string
	value  string
}

type askV2Continuation struct {
	invocationID string
	qid          string
	title        string
	steps        []askV2Step
}

// parseAskV2Select detects and decodes an ask-v2 encoded Pi select dialog.
// Every option must decode as a valid v1 ask-v2 JSON object and at least one
// kind:"meta" item must be present; plain Pi select dialogs return (nil, false).
func parseAskV2Select(title string, rawOptions []string) (*askV2Select, bool) {
	if len(rawOptions) == 0 {
		return nil, false
	}
	items := make([]askV2WireItem, len(rawOptions))
	metaIdx := -1
	for i, raw := range rawOptions {
		item, ok := parseAskV2WireItem(raw)
		if !ok {
			return nil, false
		}
		items[i] = item
		if item.Kind == "meta" && metaIdx < 0 {
			metaIdx = i
		}
	}
	if metaIdx < 0 {
		return nil, false
	}

	meta := items[metaIdx]
	parsed := &askV2Select{
		title:             title,
		header:            formatAskV2Header(title, meta),
		invocationID:      meta.InvocationID,
		qid:               meta.QID,
		multi:             meta.Multi,
		isReview:          meta.QID == "review" || meta.Label == "ask-v2 review",
		optionWireByLabel: make(map[string]string, len(rawOptions)),
	}

	usedLabels := make(map[string]int, len(rawOptions))
	for i, item := range items {
		raw := rawOptions[i]
		switch item.Kind {
		case "meta":
			continue
		case "other":
			if parsed.otherWire == "" {
				parsed.otherWire = raw
			}
			continue
		case "done":
			if parsed.doneWire == "" {
				parsed.doneWire = raw
			}
			if parsed.multi {
				continue
			}
		case "submit":
			if parsed.submitWire == "" {
				parsed.submitWire = raw
			}
		}

		label := uniqueAskV2Label(item.Label, usedLabels)
		desc := formatAskV2Description(item, slices.Contains(meta.Checked, item.Label) && !parsed.multi)
		parsed.options = append(parsed.options, askV2Option{
			Label:       label,
			Description: desc,
		})
		parsed.optionWireByLabel[label] = raw
	}
	return parsed, true
}

func parseAskV2WireItem(raw string) (askV2WireItem, bool) {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) < 2 || trimmed[0] != '{' {
		return askV2WireItem{}, false
	}
	var item askV2WireItem
	if err := json.Unmarshal([]byte(trimmed), &item); err != nil {
		return askV2WireItem{}, false
	}
	if item.V != askV2WireVersion || item.Kind == "" || item.Label == "" {
		return askV2WireItem{}, false
	}
	return item, true
}

func formatAskV2Header(title string, meta askV2WireItem) string {
	base := strings.TrimSpace(meta.Header)
	if meta.I != nil && meta.N != nil && *meta.N > 1 && *meta.I >= 0 && *meta.I < *meta.N {
		progress := fmt.Sprintf("%d из %d", *meta.I+1, *meta.N)
		if base != "" {
			return progress + " · " + base
		}
		return progress
	}
	if base != "" {
		return base
	}
	return title
}

func uniqueAskV2Label(base string, used map[string]int) string {
	used[base]++
	if used[base] == 1 {
		return base
	}
	for n := used[base]; ; n++ {
		candidate := fmt.Sprintf("%s (%d)", base, n)
		if used[candidate] == 0 {
			used[candidate] = 1
			return candidate
		}
	}
}

func formatAskV2Description(item askV2WireItem, checked bool) string {
	var parts []string
	if item.Rec {
		parts = append(parts, "Рекомендуется")
	}
	if checked {
		parts = append(parts, "Выбрано")
	}
	if d := strings.TrimSpace(item.Desc); d != "" {
		parts = append(parts, d)
	}
	if p := strings.TrimSpace(item.Preview); p != "" {
		parts = append(parts, p)
	}
	return strings.Join(parts, " · ")
}

func (a *askV2Select) questionPayload() map[string]any {
	question := map[string]any{
		"id":       questionID,
		"header":   a.header,
		"question": a.title,
		"options":  a.options,
	}
	if a.otherWire != "" {
		question["isOther"] = true
	}
	if a.multi {
		question["multiSelect"] = true
	}
	return question
}

// resolveAnswers maps human-readable user_input answers back to the sequence of
// Pi extension_ui_response steps needed by ask-v2 (first step is returned as
// immediateValue, remaining steps become an askV2Continuation).
func (a *askV2Select) resolveAnswers(values []string) (immediateValue string, cont *askV2Continuation, err error) {
	if len(values) == 0 {
		return "", nil, invalidInput("invalid Pi dialog value")
	}
	if !a.multi {
		if len(values) != 1 {
			return "", nil, invalidInput("invalid Pi dialog value")
		}
		val := values[0]
		if wire, ok := a.optionWireByLabel[val]; ok {
			return wire, nil, nil
		}
		if a.otherWire == "" || strings.TrimSpace(val) == "" {
			return "", nil, invalidInput("invalid Pi dialog value")
		}
		return a.otherWire, &askV2Continuation{
			invocationID: a.invocationID,
			qid:          a.qid,
			title:        a.title,
			steps:        []askV2Step{{method: "input", value: val}},
		}, nil
	}

	var selectedWires []string
	seenWires := make(map[string]struct{}, len(values))
	var customParts []string
	for _, val := range values {
		if wire, ok := a.optionWireByLabel[val]; ok {
			if _, dup := seenWires[wire]; !dup {
				seenWires[wire] = struct{}{}
				selectedWires = append(selectedWires, wire)
			}
			continue
		}
		if strings.TrimSpace(val) != "" {
			customParts = append(customParts, val)
		}
	}
	customText := strings.Join(customParts, "\n")
	if len(selectedWires) == 0 && customText == "" {
		return "", nil, invalidInput("invalid Pi dialog value")
	}
	if customText != "" && a.otherWire == "" {
		return "", nil, invalidInput("invalid Pi dialog value")
	}
	if customText == "" && a.doneWire == "" {
		return "", nil, invalidInput("invalid Pi dialog value")
	}

	steps := make([]askV2Step, 0, len(selectedWires)+2)
	for _, wire := range selectedWires {
		steps = append(steps, askV2Step{method: "select", value: wire})
	}
	if customText != "" {
		steps = append(steps,
			askV2Step{method: "select", value: a.otherWire},
			askV2Step{method: "input", value: customText},
		)
	} else {
		steps = append(steps, askV2Step{method: "select", value: a.doneWire})
	}

	immediate := steps[0].value
	if len(steps) > 1 {
		cont = &askV2Continuation{
			invocationID: a.invocationID,
			qid:          a.qid,
			title:        a.title,
			steps:        steps[1:],
		}
	}
	return immediate, cont, nil
}

func (c *askV2Continuation) matches(method, title string, parsed *askV2Select) bool {
	if c == nil || len(c.steps) == 0 || c.steps[0].method != method {
		return false
	}
	if method == "input" {
		return title == c.title
	}
	if method == "select" && parsed != nil {
		if c.invocationID != "" && parsed.invocationID != c.invocationID {
			return false
		}
		if c.qid != "" && parsed.qid != c.qid {
			return false
		}
		return title == c.title
	}
	return false
}
