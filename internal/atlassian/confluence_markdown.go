package atlassian

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

type storageNode struct {
	space    string
	local    string
	attrs    map[string]string
	text     string
	children []*storageNode
}

func (n *storageNode) attr(local string) string {
	return n.attrs[local]
}

func (n *storageNode) is(space, local string) bool {
	return n.space == space && n.local == local
}

func parseConfluenceStorage(storage string) (*storageNode, error) {
	dec := xml.NewDecoder(strings.NewReader(storage))
	dec.Strict = false
	dec.Entity = xml.HTMLEntity

	root := &storageNode{local: "root"}
	stack := []*storageNode{root}
	for {
		tok, err := dec.RawToken()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			local := strings.ToLower(t.Name.Local)
			node := &storageNode{
				space: t.Name.Space,
				local: local,
			}
			if len(t.Attr) > 0 {
				node.attrs = make(map[string]string, len(t.Attr))
				for _, a := range t.Attr {
					node.attrs[strings.ToLower(a.Name.Local)] = a.Value
				}
			}
			parent := stack[len(stack)-1]
			parent.children = append(parent.children, node)
			if node.space != "" || !isVoidHTMLTag(local) {
				stack = append(stack, node)
			}
		case xml.EndElement:
			local := strings.ToLower(t.Name.Local)
			// Keep stack[0] (the synthetic root) pinned so a stray </root> or
			// unmatched closing tag cannot pop the root and discard content.
			for i := len(stack) - 1; i >= 1; i-- {
				if stack[i].local == local && stack[i].space == t.Name.Space {
					stack = stack[:i]
					break
				}
			}
		case xml.CharData:
			parent := stack[len(stack)-1]
			parent.children = append(parent.children, &storageNode{text: string(t)})
		}
	}
	return root, nil
}

func isVoidHTMLTag(local string) bool {
	switch local {
	case "area", "base", "br", "col", "embed", "hr", "img", "input", "meta", "param", "source", "track", "wbr":
		return true
	default:
		return false
	}
}

type mdRenderer struct {
	list         []listFrame
	preamble     strings.Builder
	sections     []sectionBuilder
	headingStack []headingFrame
}

type listFrame struct {
	ordered bool
	index   int
}

type headingFrame struct {
	level int
	title string
}

type sectionBuilder struct {
	level     int
	title     string
	headingMD string
	rawBody   strings.Builder
	path      []string
}

type docSection struct {
	level     int
	title     string
	headingMD string
	body      string
	path      []string
}

type renderedDoc struct {
	markdown string
	headings []string
	sections []docSection
	ok       bool
}

func renderConfluenceMarkdown(storage string) renderedDoc {
	root, err := parseConfluenceStorage(storage)
	if err != nil {
		return renderedDoc{}
	}
	r := &mdRenderer{}
	r.walkFlow(root)

	parts := make([]string, 0, len(r.sections)+1)
	if pre := normalizeMarkdown(r.preamble.String()); pre != "" {
		parts = append(parts, pre)
	}
	var sections []docSection
	var headings []string
	if len(r.sections) > 0 {
		sections = make([]docSection, len(r.sections))
		headings = make([]string, len(r.sections))
		for i := range r.sections {
			sb := &r.sections[i]
			body := normalizeMarkdown(sb.rawBody.String())
			sections[i] = docSection{
				level:     sb.level,
				title:     sb.title,
				headingMD: sb.headingMD,
				body:      body,
				path:      sb.path,
			}
			headings[i] = strings.Repeat("#", sb.level) + " " + sb.title
			if body != "" {
				parts = append(parts, sb.headingMD+"\n\n"+body)
			} else {
				parts = append(parts, sb.headingMD)
			}
		}
	}
	return renderedDoc{
		markdown: strings.Join(parts, "\n\n"),
		headings: headings,
		sections: sections,
		ok:       true,
	}
}

func (r *mdRenderer) currentBuf() *strings.Builder {
	if len(r.sections) > 0 {
		return &r.sections[len(r.sections)-1].rawBody
	}
	return &r.preamble
}

func (r *mdRenderer) write(s string) {
	if s != "" {
		r.currentBuf().WriteString(s)
	}
}

func (r *mdRenderer) openHeading(n *storageNode) {
	level := int(n.local[1] - '0')
	content := collapseSpaces(r.renderChildren(n))
	if content == "" {
		return
	}
	headingMD := strings.Repeat("#", level) + " " + content
	title := stripInlineMarkdown(content)
	if title == "" {
		r.write("\n\n" + headingMD + "\n\n")
		return
	}
	for len(r.headingStack) > 0 && r.headingStack[len(r.headingStack)-1].level >= level {
		r.headingStack = r.headingStack[:len(r.headingStack)-1]
	}
	r.headingStack = append(r.headingStack, headingFrame{level: level, title: title})
	path := make([]string, len(r.headingStack))
	for i, f := range r.headingStack {
		path[i] = f.title
	}
	r.sections = append(r.sections, sectionBuilder{
		level:     level,
		title:     title,
		headingMD: headingMD,
		path:      path,
	})
}

// walkFlow walks top-level and structural layout nodes so only real document
// headings open sections. Nested/inline containers (p, table, blockquote,
// lists, callout macros, inline tags) render as subtrees via renderNode without
// adding entries to the outline or splitting sections.
func (r *mdRenderer) walkFlow(n *storageNode) {
	if n.local == "" {
		r.write(cleanInlineText(n.text))
		return
	}
	if n.space == "ac" {
		r.walkACFlow(n)
		return
	}
	if n.space == "ri" {
		return
	}
	switch n.local {
	case "root", "div", "section", "article", "header", "footer", "main":
		for _, ch := range n.children {
			r.walkFlow(ch)
		}
	case "h1", "h2", "h3", "h4", "h5", "h6":
		r.openHeading(n)
	case "p", "br", "hr", "strong", "b", "em", "i", "del", "s", "strike",
		"code", "tt", "kbd", "pre", "a", "blockquote", "ul", "ol", "li",
		"table", "tr", "th", "td", "tbody", "thead", "tfoot", "colgroup", "col",
		"img", "span", "time", "u", "sup", "sub", "small", "big", "font":
		r.write(r.renderNode(n))
	default:
		for _, ch := range n.children {
			r.walkFlow(ch)
		}
	}
}

func (r *mdRenderer) walkACFlow(n *storageNode) {
	switch n.local {
	case "structured-macro":
		name, params, plainBody, richBody := macroParts(n)
		switch name {
		case "expand":
			if title := params["title"]; title != "" {
				r.write("\n\n**" + title + "**\n\n")
			}
			if richBody != nil {
				for _, ch := range richBody.children {
					r.walkFlow(ch)
				}
			} else if strings.TrimSpace(plainBody) != "" {
				r.write("\n\n" + strings.TrimSpace(plainBody) + "\n\n")
			}
		case "toc", "anchor", "children", "pagetree", "jira", "status",
			"code", "noformat", "info", "note", "warning", "tip", "panel",
			"drawio", "mermaid-cloud", "mermaid":
			r.write(r.renderMacro(n))
		default:
			if richBody != nil {
				sectionsBefore := len(r.sections)
				lenBefore := r.currentBuf().Len()
				r.write("\n\n")
				for _, ch := range richBody.children {
					r.walkFlow(ch)
				}
				r.write("\n\n")
				if len(r.sections) == sectionsBefore && strings.TrimSpace(r.currentBuf().String()[lenBefore:]) == "" && strings.TrimSpace(plainBody) != "" {
					r.write("\n\n" + strings.TrimSpace(plainBody) + "\n\n")
				}
			} else if strings.TrimSpace(plainBody) != "" {
				r.write("\n\n" + strings.TrimSpace(plainBody) + "\n\n")
			}
		}
	case "link", "image", "task-list", "task", "emoticon":
		r.write(r.renderAC(n))
	default:
		for _, ch := range n.children {
			r.walkFlow(ch)
		}
	}
}

func (r *mdRenderer) renderChildren(n *storageNode) string {
	var b strings.Builder
	for _, ch := range n.children {
		b.WriteString(r.renderNode(ch))
	}
	return b.String()
}

func (r *mdRenderer) renderNode(n *storageNode) string {
	if n.local == "" {
		return cleanInlineText(n.text)
	}
	if n.space == "ac" {
		return r.renderAC(n)
	}
	if n.space == "ri" {
		return ""
	}
	switch n.local {
	case "root", "div", "span", "section", "article", "header", "footer", "main", "time", "u", "sup", "sub", "small", "big", "font", "tbody", "thead", "tfoot", "colgroup", "col":
		return r.renderChildren(n)
	case "h1", "h2", "h3", "h4", "h5", "h6":
		level := int(n.local[1] - '0')
		content := collapseSpaces(r.renderChildren(n))
		if content == "" {
			return ""
		}
		prefix := strings.Repeat("#", level)
		return "\n\n" + prefix + " " + content + "\n\n"
	case "p":
		content := strings.TrimSpace(r.renderChildren(n))
		if content == "" {
			return ""
		}
		return "\n\n" + content + "\n\n"
	case "br":
		return "\n"
	case "hr":
		return "\n\n---\n\n"
	case "strong", "b":
		return wrapInline(r.renderChildren(n), "**")
	case "em", "i":
		return wrapInline(r.renderChildren(n), "*")
	case "del", "s", "strike":
		return wrapInline(r.renderChildren(n), "~~")
	case "code", "tt", "kbd":
		content := strings.TrimSpace(extractRawText(n))
		if content == "" {
			return ""
		}
		if strings.Contains(content, "`") {
			return "`` " + content + " ``"
		}
		return "`" + content + "`"
	case "pre":
		return renderCodeFence("", extractRawText(n))
	case "a":
		href := strings.TrimSpace(n.attr("href"))
		label := collapseSpaces(r.renderChildren(n))
		if href == "" {
			return label
		}
		if label == "" {
			return href
		}
		if label == href {
			return label
		}
		return "[" + label + "](" + href + ")"
	case "blockquote":
		content := normalizeMarkdown(r.renderChildren(n))
		if content == "" {
			return ""
		}
		return "\n\n" + prefixBlockquote(content) + "\n\n"
	case "ul":
		return r.renderList(n, false)
	case "ol":
		return r.renderList(n, true)
	case "li":
		return r.renderListItem(n)
	case "table":
		return r.renderTable(n)
	case "img":
		alt := strings.TrimSpace(n.attr("alt"))
		src := strings.TrimSpace(n.attr("src"))
		if src == "" {
			return alt
		}
		return "![" + alt + "](" + src + ")"
	default:
		return r.renderChildren(n)
	}
}

func (r *mdRenderer) renderList(n *storageNode, ordered bool) string {
	r.list = append(r.list, listFrame{ordered: ordered})
	var b strings.Builder
	for _, ch := range n.children {
		if ch.local == "li" {
			b.WriteString(r.renderListItem(ch))
		}
	}
	r.list = r.list[:len(r.list)-1]
	if b.Len() == 0 {
		return ""
	}
	if len(r.list) == 0 {
		return "\n\n" + b.String() + "\n\n"
	}
	return "\n" + b.String()
}

func (r *mdRenderer) renderListItem(n *storageNode) string {
	depth := max(len(r.list)-1, 0)
	indent := strings.Repeat("  ", depth)
	marker := "- "
	if len(r.list) > 0 {
		top := &r.list[len(r.list)-1]
		top.index++
		if top.ordered {
			marker = strconv.Itoa(top.index) + ". "
		}
	}
	var inline strings.Builder
	var nested strings.Builder
	for _, ch := range n.children {
		if ch.local == "ul" || ch.local == "ol" {
			nested.WriteString(r.renderNode(ch))
		} else {
			inline.WriteString(r.renderNode(ch))
		}
	}
	text := normalizeMarkdown(inline.String())
	text = strings.ReplaceAll(text, "\n\n", "\n")
	text = strings.ReplaceAll(text, "\n", "\n"+indent+"  ")
	var out strings.Builder
	out.WriteString(indent)
	out.WriteString(marker)
	out.WriteString(text)
	out.WriteByte('\n')
	if nested.Len() > 0 {
		out.WriteString(strings.TrimPrefix(nested.String(), "\n"))
	}
	return out.String()
}

func (r *mdRenderer) renderTable(n *storageNode) string {
	var rows []*storageNode
	collectTableRows(n, &rows)
	if len(rows) == 0 {
		return ""
	}
	grid := make([][]string, 0, len(rows))
	maxCols := 0
	for _, row := range rows {
		var cells []string
		for _, cell := range row.children {
			if cell.local != "th" && cell.local != "td" {
				continue
			}
			cells = append(cells, r.renderTableCell(cell))
		}
		if len(cells) == 0 {
			continue
		}
		if len(cells) > maxCols {
			maxCols = len(cells)
		}
		grid = append(grid, cells)
	}
	if len(grid) == 0 || maxCols == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\n")
	writeRow := func(cells []string) {
		b.WriteByte('|')
		for i := range maxCols {
			val := ""
			if i < len(cells) {
				val = cells[i]
			}
			b.WriteByte(' ')
			b.WriteString(val)
			b.WriteString(" |")
		}
		b.WriteByte('\n')
	}
	writeRow(grid[0])
	b.WriteByte('|')
	for range maxCols {
		b.WriteString(" --- |")
	}
	b.WriteByte('\n')
	for _, row := range grid[1:] {
		writeRow(row)
	}
	b.WriteByte('\n')
	return b.String()
}

func collectTableRows(n *storageNode, rows *[]*storageNode) {
	for _, ch := range n.children {
		switch ch.local {
		case "tr":
			*rows = append(*rows, ch)
		case "thead", "tbody", "tfoot":
			collectTableRows(ch, rows)
		}
	}
}

func (r *mdRenderer) renderTableCell(cell *storageNode) string {
	rendered := normalizeMarkdown(r.renderChildren(cell))
	if rendered == "" {
		return ""
	}
	rendered = strings.ReplaceAll(rendered, "|", `\|`)
	lines := strings.Split(rendered, "\n")
	parts := make([]string, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line != "" {
			parts = append(parts, line)
		}
	}
	return strings.Join(parts, "<br>")
}

func (r *mdRenderer) renderAC(n *storageNode) string {
	switch n.local {
	case "structured-macro":
		return r.renderMacro(n)
	case "link":
		return r.renderACLink(n)
	case "image":
		return r.renderACImage(n)
	case "task-list":
		return "\n\n" + r.renderChildren(n) + "\n\n"
	case "task":
		status := ""
		var body string
		for _, ch := range n.children {
			if ch.is("ac", "task-status") {
				status = strings.TrimSpace(extractRawText(ch))
			} else if ch.is("ac", "task-body") {
				body = collapseSpaces(r.renderChildren(ch))
			}
		}
		mark := "[ ] "
		if strings.EqualFold(status, "complete") {
			mark = "[x] "
		}
		if body == "" {
			return ""
		}
		return "- " + mark + body + "\n"
	case "emoticon":
		if name := strings.TrimSpace(n.attr("name")); name != "" {
			return ":" + name + ":"
		}
		return ""
	default:
		return r.renderChildren(n)
	}
}

func macroParts(n *storageNode) (name string, params map[string]string, plainBody string, richBody *storageNode) {
	name = strings.ToLower(strings.TrimSpace(n.attr("name")))
	params = map[string]string{}
	for _, ch := range n.children {
		switch {
		case ch.is("ac", "parameter"):
			key := strings.ToLower(strings.TrimSpace(ch.attr("name")))
			val := strings.TrimSpace(extractRawText(ch))
			if key != "" && val != "" {
				params[key] = val
			}
		case ch.is("ac", "plain-text-body"):
			plainBody = extractRawText(ch)
		case ch.is("ac", "rich-text-body"):
			richBody = ch
		}
	}
	return name, params, plainBody, richBody
}

func (r *mdRenderer) renderMacro(n *storageNode) string {
	name, params, plainBody, richBody := macroParts(n)
	switch name {
	case "toc", "anchor", "children", "pagetree":
		return ""
	case "jira":
		if key := params["key"]; key != "" {
			return "[" + key + "]"
		}
		if jql := params["jqlquery"]; jql != "" {
			return "[jira: " + jql + "]"
		}
		return ""
	case "status":
		if title := params["title"]; title != "" {
			return "[" + title + "]"
		}
		return ""
	case "code", "noformat":
		return renderCodeFence(params["language"], plainBody)
	case "expand":
		var b strings.Builder
		if title := params["title"]; title != "" {
			b.WriteString("\n\n**" + title + "**\n\n")
		}
		if richBody != nil {
			b.WriteString(r.renderChildren(richBody))
		} else if strings.TrimSpace(plainBody) != "" {
			b.WriteString("\n\n" + strings.TrimSpace(plainBody) + "\n\n")
		}
		return b.String()
	case "info", "note", "warning", "tip", "panel":
		var header string
		if title := params["title"]; title != "" {
			header = "**" + strings.ToUpper(name) + ": " + title + "**"
		} else if name != "panel" {
			header = "**" + strings.ToUpper(name) + "**"
		}
		var body string
		if richBody != nil {
			body = normalizeMarkdown(r.renderChildren(richBody))
		} else {
			body = strings.TrimSpace(plainBody)
		}
		combined := body
		if header != "" && body != "" {
			combined = header + "\n" + body
		} else if header != "" {
			combined = header
		}
		if combined == "" {
			return ""
		}
		return "\n\n" + prefixBlockquote(combined) + "\n\n"
	case "drawio":
		diag := params["diagramname"]
		if diag == "" {
			diag = "unnamed"
		}
		if rev := params["revision"]; rev != "" {
			return "\n\n[drawio diagram: " + diag + " (rev " + rev + ")]\n\n"
		}
		return "\n\n[drawio diagram: " + diag + "]\n\n"
	case "mermaid-cloud", "mermaid":
		if strings.TrimSpace(plainBody) != "" {
			return renderCodeFence("mermaid", plainBody)
		}
		file := params["filename"]
		if file == "" {
			file = "unnamed"
		}
		if rev := params["revision"]; rev != "" {
			return "\n\n[mermaid diagram: " + file + " (rev " + rev + ")]\n\n"
		}
		return "\n\n[mermaid diagram: " + file + "]\n\n"
	default:
		if richBody != nil {
			if body := normalizeMarkdown(r.renderChildren(richBody)); body != "" {
				return "\n\n" + body + "\n\n"
			}
		}
		if strings.TrimSpace(plainBody) != "" {
			return "\n\n" + strings.TrimSpace(plainBody) + "\n\n"
		}
		return ""
	}
}

func (r *mdRenderer) renderACLink(n *storageNode) string {
	var pageTitle, spaceKey, attachment, label string
	for _, ch := range n.children {
		switch {
		case ch.is("ri", "page"):
			pageTitle = strings.TrimSpace(ch.attr("content-title"))
			spaceKey = strings.TrimSpace(ch.attr("space-key"))
		case ch.is("ri", "attachment"):
			attachment = strings.TrimSpace(ch.attr("filename"))
		case ch.is("ac", "plain-text-link-body"):
			label = collapseSpaces(extractRawText(ch))
		case ch.is("ac", "link-body"):
			label = collapseSpaces(r.renderChildren(ch))
		}
	}
	if pageTitle != "" {
		target := pageTitle
		if spaceKey != "" {
			target = spaceKey + ":" + pageTitle
		}
		if label == "" {
			label = pageTitle
		}
		return "[" + label + "](confluence:" + target + ")"
	}
	if attachment != "" {
		if label == "" {
			label = attachment
		}
		return "[" + label + "](attachment:" + attachment + ")"
	}
	return label
}

func (r *mdRenderer) renderACImage(n *storageNode) string {
	alt := strings.TrimSpace(n.attr("alt"))
	for _, ch := range n.children {
		switch {
		case ch.is("ri", "attachment"):
			file := strings.TrimSpace(ch.attr("filename"))
			if file != "" {
				if alt == "" {
					alt = file
				}
				return "![" + alt + "](attachment:" + file + ")"
			}
		case ch.is("ri", "url"):
			val := strings.TrimSpace(ch.attr("value"))
			if val != "" {
				return "![" + alt + "](" + val + ")"
			}
		}
	}
	return ""
}

func renderCodeFence(lang, code string) string {
	code = strings.Trim(strings.ReplaceAll(code, "\r\n", "\n"), "\n")
	if code == "" {
		return ""
	}
	fence := "```"
	for strings.Contains(code, fence) {
		fence += "`"
	}
	lang = strings.TrimSpace(lang)
	return "\n\n" + fence + lang + "\n" + code + "\n" + fence + "\n\n"
}

func extractRawText(n *storageNode) string {
	if n.local == "" {
		return n.text
	}
	var b strings.Builder
	for _, ch := range n.children {
		b.WriteString(extractRawText(ch))
	}
	return b.String()
}

func cleanInlineText(s string) string {
	s = strings.ReplaceAll(s, "\u00a0", " ")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return s
}

func collapseSpaces(s string) string {
	return strings.Join(strings.Fields(cleanInlineText(s)), " ")
}

func wrapInline(s, delim string) string {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return ""
	}
	lead := ""
	if strings.HasPrefix(s, " ") || strings.HasPrefix(s, "\n") {
		lead = " "
	}
	trail := ""
	if strings.HasSuffix(s, " ") || strings.HasSuffix(s, "\n") {
		trail = " "
	}
	return lead + delim + trimmed + delim + trail
}

func prefixBlockquote(s string) string {
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			lines[i] = ">"
		} else {
			lines[i] = "> " + line
		}
	}
	return strings.Join(lines, "\n")
}

type fenceState struct {
	marker string
}

// step updates fence state for a trimmed Markdown line and reports whether the
// line belongs to a fenced code block (including its opening and closing lines).
func (f *fenceState) step(trimmed string) bool {
	if f.marker == "" {
		if strings.HasPrefix(trimmed, "```") {
			marker := leadingBackticks(trimmed)
			// CommonMark backtick info strings cannot contain backticks, so a
			// line like ```foo``` at column 0 is inline code, not a fence.
			if !strings.Contains(trimmed[len(marker):], "`") {
				f.marker = marker
				return true
			}
		}
		return false
	}
	if strings.HasPrefix(trimmed, f.marker) && strings.Trim(trimmed, "`") == "" {
		f.marker = ""
	}
	return true
}

func normalizeMarkdown(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	lines := strings.Split(s, "\n")
	var out []string
	blankRun := 0
	var fence fenceState
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if fence.step(trimmed) {
			blankRun = 0
			out = append(out, line)
			continue
		}
		if trimmed == "" {
			if len(out) == 0 || blankRun >= 1 {
				continue
			}
			blankRun++
			out = append(out, "")
			continue
		}
		blankRun = 0
		out = append(out, strings.TrimRight(line, " \t"))
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// extractSection returns the Markdown for the section matching sectionQuery
// together with its subsections (until the next heading of equal or higher
// level) and a canonical key identifying the matched section.
func (d renderedDoc) extractSection(sectionQuery string) (string, string, error) {
	if strings.TrimSpace(sectionQuery) == "" {
		return d.markdown, "", nil
	}
	labels, ordinals := sectionLabels(d.sections)
	matches := d.matchSections(sectionQuery)
	if len(matches) == 0 {
		if base, wantOrd, ok := parseOrdinalSuffix(sectionQuery); ok {
			for _, idx := range d.matchSections(base) {
				if ordinals[idx] == wantOrd {
					matches = append(matches, idx)
				}
			}
		}
	}
	switch len(matches) {
	case 0:
		return "", "", sectionNotFoundError(sectionQuery, d.headings)
	case 1:
		idx := matches[0]
		return d.renderSectionRange(idx), labels[idx], nil
	default:
		matchedLabels := make([]string, len(matches))
		for i, idx := range matches {
			matchedLabels[i] = labels[idx]
		}
		return "", "", sectionAmbiguousError(sectionQuery, matchedLabels)
	}
}

func (d renderedDoc) matchSections(query string) []int {
	needle := normalizeSectionQuery(query)
	if needle == "" {
		return nil
	}
	// Search full section titles first (exact, then substring) so headings
	// whose titles contain '>' remain directly selectable.
	var exact []int
	for i, sec := range d.sections {
		if strings.ToLower(sec.title) == needle {
			exact = append(exact, i)
		}
	}
	if len(exact) > 0 {
		return exact
	}
	var sub []int
	for i, sec := range d.sections {
		if strings.Contains(strings.ToLower(sec.title), needle) {
			sub = append(sub, i)
		}
	}
	if len(sub) > 0 {
		return sub
	}
	// Fall back to '>' ancestor-path suffix matching when no full title matched.
	if !strings.Contains(query, ">") {
		return nil
	}
	rawSegs := strings.Split(query, ">")
	segs := make([]string, 0, len(rawSegs))
	for _, seg := range rawSegs {
		norm := normalizeSectionQuery(seg)
		if norm == "" {
			return nil
		}
		segs = append(segs, norm)
	}
	var pathFullExact []int
	var pathExact []int
	for i, sec := range d.sections {
		if pathSuffixMatches(sec.path, segs, true) {
			if len(sec.path) == len(segs) {
				pathFullExact = append(pathFullExact, i)
			}
			pathExact = append(pathExact, i)
		}
	}
	if len(pathFullExact) > 0 {
		return pathFullExact
	}
	if len(pathExact) > 0 {
		return pathExact
	}
	var pathSub []int
	for i, sec := range d.sections {
		if pathSuffixMatches(sec.path, segs, false) {
			pathSub = append(pathSub, i)
		}
	}
	return pathSub
}

func pathSuffixMatches(path, segs []string, exact bool) bool {
	if len(path) < len(segs) {
		return false
	}
	offset := len(path) - len(segs)
	for i, seg := range segs {
		got := strings.ToLower(path[offset+i])
		if exact {
			if got != seg {
				return false
			}
		} else if !strings.Contains(got, seg) {
			return false
		}
	}
	return true
}

func sectionLabels(sections []docSection) ([]string, []int) {
	pathCounts := make(map[string]int, len(sections))
	titleCounts := make(map[string]int, len(sections))
	keys := make([]string, len(sections))
	for i, sec := range sections {
		k := strings.ToLower(strings.Join(sec.path, "\x00"))
		keys[i] = k
		pathCounts[k]++
		titleCounts[strings.ToLower(sec.title)]++
	}
	seen := make(map[string]int, len(pathCounts))
	labels := make([]string, len(sections))
	ordinals := make([]int, len(sections))
	for i, sec := range sections {
		base := strings.Join(sec.path, " > ")
		k := keys[i]
		// Assign an ordinal when multiple sections share the exact same full path, or when
		// a top-level section shares its bare title with another nested section (otherwise
		// re-querying its bare label would remain ambiguous).
		needsOrdinal := pathCounts[k] > 1 || (len(sec.path) == 1 && titleCounts[strings.ToLower(sec.title)] > 1)
		if needsOrdinal {
			seen[k]++
			ordinals[i] = seen[k]
			labels[i] = fmt.Sprintf("%s [%d]", base, seen[k])
		} else {
			labels[i] = base
		}
	}
	return labels, ordinals
}

func parseOrdinalSuffix(q string) (string, int, bool) {
	s := strings.TrimSpace(q)
	if !strings.HasSuffix(s, "]") {
		return "", 0, false
	}
	open := strings.LastIndexByte(s, '[')
	if open <= 0 {
		return "", 0, false
	}
	numStr := s[open+1 : len(s)-1]
	if numStr == "" || numStr[0] == '0' {
		return "", 0, false
	}
	n, err := strconv.Atoi(numStr)
	if err != nil || n <= 0 {
		return "", 0, false
	}
	base := strings.TrimSpace(s[:open])
	if base == "" {
		return "", 0, false
	}
	return base, n, true
}

func (d renderedDoc) renderSectionRange(start int) string {
	end := len(d.sections)
	for j := start + 1; j < len(d.sections); j++ {
		if d.sections[j].level <= d.sections[start].level {
			end = j
			break
		}
	}
	parts := make([]string, 0, end-start)
	for j := start; j < end; j++ {
		sec := d.sections[j]
		if sec.body != "" {
			parts = append(parts, sec.headingMD+"\n\n"+sec.body)
		} else {
			parts = append(parts, sec.headingMD)
		}
	}
	return strings.Join(parts, "\n\n")
}

func sectionNotFoundError(section string, headings []string) error {
	if len(headings) == 0 {
		return fmt.Errorf("section %q not found (page has no headings)", section)
	}
	const maxList = 15
	shown := headings
	suffix := ""
	if len(shown) > maxList {
		shown = shown[:maxList]
		suffix = fmt.Sprintf(" (+%d more)", len(headings)-maxList)
	}
	return fmt.Errorf("section %q not found; available headings: %s%s", section, strings.Join(shown, ", "), suffix)
}

func sectionAmbiguousError(section string, matches []string) error {
	const maxList = 15
	shown := matches
	suffix := ""
	if len(shown) > maxList {
		shown = shown[:maxList]
		suffix = fmt.Sprintf(" (+%d more)", len(matches)-maxList)
	}
	quoted := make([]string, len(shown))
	for i, m := range shown {
		quoted[i] = fmt.Sprintf("%q", m)
	}
	return fmt.Errorf("section %q is ambiguous; matching sections: %s%s", section, strings.Join(quoted, ", "), suffix)
}

func normalizeSectionQuery(q string) string {
	s := strings.TrimSpace(q)
	// Accept headings copied verbatim from item.Headings (e.g. "## Section").
	level := 0
	for level < len(s) && level < 6 && s[level] == '#' {
		level++
	}
	if level > 0 && level < len(s) && s[level] == ' ' {
		s = s[level+1:]
	}
	return strings.ToLower(stripInlineMarkdown(s))
}

func leadingBackticks(s string) string {
	n := 0
	for n < len(s) && s[n] == '`' {
		n++
	}
	return s[:n]
}

func stripInlineMarkdown(s string) string {
	// Unwrap Markdown links/images [label](target) -> label (supporting nested
	// brackets such as [[DP] API](...)) while keeping plain bracketed tokens
	// such as [APP-11] intact.
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		start := i
		if s[i] == '!' && i+1 < len(s) && s[i+1] == '[' {
			start = i + 1
		}
		if s[start] == '[' {
			if closeBracket, ok := findMatchingDelim(s, start, '[', ']'); ok && closeBracket+1 < len(s) && s[closeBracket+1] == '(' {
				if closeParen, ok := findMatchingDelim(s, closeBracket+1, '(', ')'); ok {
					b.WriteString(s[start+1 : closeBracket])
					i = closeParen + 1
					continue
				}
			}
		}
		b.WriteByte(s[i])
		i++
	}
	plain := strings.NewReplacer("`", "", "**", "", "*", "", "~~", "").Replace(b.String())
	return collapseSpaces(plain)
}

func findMatchingDelim(s string, openIdx int, openChar, closeChar byte) (int, bool) {
	depth := 0
	for i := openIdx; i < len(s); i++ {
		switch s[i] {
		case openChar:
			depth++
		case closeChar:
			depth--
			if depth == 0 {
				return i, true
			}
		}
	}
	return -1, false
}
