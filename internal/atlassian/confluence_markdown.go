package atlassian

import (
	"encoding/xml"
	"errors"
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
	list []listFrame
}

type listFrame struct {
	ordered bool
	index   int
}

func renderConfluenceMarkdown(storage string) (string, []string, bool) {
	root, err := parseConfluenceStorage(storage)
	if err != nil {
		return "", nil, false
	}
	r := &mdRenderer{}
	md := normalizeMarkdown(r.renderChildren(root))
	scanned := scanMarkdownHeadings(md)
	headings := make([]string, 0, len(scanned))
	for _, h := range scanned {
		headings = append(headings, strings.Repeat("#", h.level)+" "+h.title)
	}
	return md, headings, true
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

func (r *mdRenderer) renderMacro(n *storageNode) string {
	name := strings.ToLower(strings.TrimSpace(n.attr("name")))
	params := map[string]string{}
	var plainBody string
	var richBody *storageNode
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

type markdownHeading struct {
	line  int
	level int
	title string
}

func scanMarkdownHeadings(markdown string) []markdownHeading {
	lines := strings.Split(markdown, "\n")
	var headings []markdownHeading
	var fence fenceState
	for i, line := range lines {
		if fence.step(strings.TrimSpace(line)) {
			continue
		}
		if level, title, ok := parseMarkdownHeading(line); ok {
			headings = append(headings, markdownHeading{line: i, level: level, title: title})
		}
	}
	return headings
}

// extractMarkdownSection returns the Markdown section whose heading matches
// sectionQuery (exact case-insensitive match first, otherwise substring match)
// through the next heading of equal or higher level, skipping fenced code.
func extractMarkdownSection(markdown, sectionQuery string) (string, bool) {
	if strings.TrimSpace(sectionQuery) == "" {
		return markdown, true
	}
	needle := normalizeSectionQuery(sectionQuery)
	if needle == "" {
		return "", false
	}
	lines := strings.Split(markdown, "\n")
	headings := scanMarkdownHeadings(markdown)
	matchIdx := -1
	for i, h := range headings {
		if strings.EqualFold(h.title, needle) {
			matchIdx = i
			break
		}
	}
	if matchIdx == -1 {
		for i, h := range headings {
			if strings.Contains(strings.ToLower(h.title), needle) {
				matchIdx = i
				break
			}
		}
	}
	if matchIdx == -1 {
		return "", false
	}
	start := headings[matchIdx].line
	end := len(lines)
	for _, next := range headings[matchIdx+1:] {
		if next.level <= headings[matchIdx].level {
			end = next.line
			break
		}
	}
	return strings.TrimSpace(strings.Join(lines[start:end], "\n")), true
}

func normalizeSectionQuery(q string) string {
	s := strings.TrimSpace(q)
	// Accept headings copied verbatim from item.Headings (e.g. "## Section").
	if _, title, ok := parseMarkdownHeading(s); ok {
		return strings.ToLower(title)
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

func parseMarkdownHeading(line string) (int, string, bool) {
	if !strings.HasPrefix(line, "#") {
		return 0, "", false
	}
	level := 0
	for level < len(line) && level < 6 && line[level] == '#' {
		level++
	}
	if level == 0 || level >= len(line) || line[level] != ' ' {
		return 0, "", false
	}
	plain := stripInlineMarkdown(line[level+1:])
	if plain == "" {
		return 0, "", false
	}
	return level, plain, true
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
