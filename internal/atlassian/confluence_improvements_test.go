package atlassian

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfluenceMarkdownConversionSectionsAndAttachments(t *testing.T) {
	const storage = `<ac:structured-macro ac:name="toc" ac:macro-id="1" />` +
		`<table><tbody>` +
		`<tr><th><p>Задача</p></th><th><p>Описание</p></th></tr>` +
		`<tr><td class="highlight-#fffae6" data-highlight-colour="#fffae6"><p><ac:structured-macro ac:name="jira" ac:macro-id="2"><ac:parameter ac:name="key">APP-11</ac:parameter></ac:structured-macro></p></td><td><p>Добавлен метод</p><p>Вторая строка</p></td></tr>` +
		`</tbody></table>` +
		`<h1><code>GET</code> Get Instance</h1>` +
		`<p>см. <ac:link><ri:page ri:content-title="Service API Validation" /><ac:plain-text-link-body><![CDATA[Проверки]]></ac:plain-text-link-body></ac:link></p>` +
		`<h2>Пример</h2>` +
		`<ac:structured-macro ac:name="code"><ac:parameter ac:name="language">bash</ac:parameter><ac:plain-text-body><![CDATA[# bash comment not a heading
curl https://example.test]]></ac:plain-text-body></ac:structured-macro>` +
		`<ac:structured-macro ac:name="mermaid-cloud"><ac:parameter ac:name="filename">Service-erDiagram</ac:parameter><ac:parameter ac:name="revision">1</ac:parameter></ac:structured-macro>` +
		`<ac:structured-macro ac:name="drawio"><ac:parameter ac:name="diagramName">Product Gateway</ac:parameter><ac:parameter ac:name="revision">3</ac:parameter></ac:structured-macro>` +
		`<h1><code>GET</code> List Garbage Collector Runs</h1>` +
		`<ul><li><strong>Статус</strong>: RUNNING</li><li><em>Конец</em></li></ul>` +
		`<ac:structured-macro ac:name="expand"><ac:parameter ac:name="title">Ответ JSON</ac:parameter><ac:rich-text-body><ac:structured-macro ac:name="code"><ac:parameter ac:name="language">json</ac:parameter><ac:plain-text-body><![CDATA[{"runs":[]}]]></ac:plain-text-body></ac:structured-macro></ac:rich-text-body></ac:structured-macro>`

	s, login := serviceFor(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/api/user/current":
			_, _ = fmt.Fprint(w, `{"username":"reader"}`)
		case "/rest/api/content/500":
			_, _ = fmt.Fprintf(w, `{"id":"500","type":"page","title":"Service Endpoints","space":{"key":"APP"},"version":{"number":26,"when":"2026-11-19T17:36:47Z"},"body":{"storage":{"value":%q}}}`, storage)
		case "/rest/api/content/500/child/attachment":
			_, _ = fmt.Fprint(w, `{"results":[
				{"id":"901","title":"Service-erDiagram","metadata":{"mediaType":"application/octet-stream"},"extensions":{"fileSize":65},"version":{"when":"2026-11-19T17:00:00Z","by":{"displayName":"Analyst"}}},
				{"id":"902","title":"Product Gateway","extensions":{"mediaType":"application/vnd.jgraph.mxfile","fileSize":1024}}
			]}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})
	mustConnect(t, s, confluence, login)

	// Default markdown mode produces compact output, headings outline, and attachments.
	res := mustQuery(t, s, Query{Operation: ConfluencePage, PageID: "500"})
	item := res.Items[0]
	for _, want := range []string{
		"| Задача | Описание |",
		"| [APP-11] | Добавлен метод<br>Вторая строка |",
		"[Проверки](confluence:Service API Validation)",
		"```bash\n# bash comment not a heading\ncurl https://example.test\n```",
		"[mermaid diagram: Service-erDiagram (rev 1)]",
		"[drawio diagram: Product Gateway (rev 3)]",
		"**Ответ JSON**",
		"```json\n{\"runs\":[]}\n```",
	} {
		if !strings.Contains(item.Body, want) {
			t.Errorf("markdown missing %q\nbody:\n%s", want, item.Body)
		}
	}
	if strings.Contains(item.Body, "ac:macro-id") || strings.Contains(item.Body, "highlight-#fffae6") {
		t.Fatalf("storage boilerplate leaked into markdown:\n%s", item.Body)
	}
	if len(item.Headings) != 3 || item.Headings[0] != "# GET Get Instance" || item.Headings[1] != "## Пример" || item.Headings[2] != "# GET List Garbage Collector Runs" {
		t.Fatalf("unexpected headings: %#v", item.Headings)
	}
	if len(item.Attachments) != 2 || item.Attachments[0].ID != "901" || item.Attachments[0].Filename != "Service-erDiagram" || item.Attachments[1].MimeType != "application/vnd.jgraph.mxfile" {
		t.Fatalf("unexpected attachments: %+v", item.Attachments)
	}

	// Section filter returns only the requested section while preserving full headings outline.
	secRes := mustQuery(t, s, Query{Operation: ConfluencePage, PageID: "500", Section: "List Garbage Collector Runs"})
	secItem := secRes.Items[0]
	if !strings.Contains(secItem.Body, "List Garbage Collector Runs") || !strings.Contains(secItem.Body, `{"runs":[]}`) {
		t.Fatalf("section body missing expected content:\n%s", secItem.Body)
	}
	if strings.Contains(secItem.Body, "Get Instance") || strings.Contains(secItem.Body, "Service-erDiagram") {
		t.Fatalf("section body leaked prior section:\n%s", secItem.Body)
	}
	if len(secItem.Headings) != 3 {
		t.Fatalf("section response lost page headings: %#v", secItem.Headings)
	}

	// Code-fence comment inside "## Пример" must not truncate section extraction.
	exampleRes := mustQuery(t, s, Query{Operation: ConfluencePage, PageID: "500", Section: "Пример"})
	if !strings.Contains(exampleRes.Items[0].Body, "Product Gateway") {
		t.Fatalf("code fence '#' prematurely ended section:\n%s", exampleRes.Items[0].Body)
	}

	// Raw storage mode preserves exact storage markup and still exposes headings.
	rawRes := mustQuery(t, s, Query{Operation: ConfluencePage, PageID: "500", Format: "storage"})
	if rawRes.Items[0].Body != storage || len(rawRes.Items[0].Headings) != 3 {
		t.Fatalf("storage mode mismatch: len=%d headings=%v", len(rawRes.Items[0].Body), rawRes.Items[0].Headings)
	}

	// Validation errors.
	for _, bad := range []Query{
		{Operation: ConfluencePage, PageID: "500", Format: "html"},
		{Operation: ConfluencePage, PageID: "500", Format: "storage", Section: "Пример"},
		{Operation: ConfluencePage, PageID: "500", Section: "Nonexistent Heading"},
		{Operation: ConfluenceSearch, EpicKey: "APP-1"},
	} {
		if _, err := s.Query(t.Context(), bad); err == nil {
			t.Errorf("accepted invalid Confluence query %+v", bad)
		}
	}
}

func TestDownloadConfluenceAttachmentDataCenterAndGuards(t *testing.T) {
	const mermaidSrc = "sequenceDiagram\n    actor u as User\n    u->>api: GET\n"
	s, login := serviceFor(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/api/user/current":
			_, _ = fmt.Fprint(w, `{"username":"reader"}`)
		case "/rest/api/content/800":
			_, _ = fmt.Fprint(w, `{"id":"800","type":"page","title":"GC","space":{"key":"APP"}}`)
		case "/rest/api/content/999":
			_, _ = fmt.Fprint(w, `{"id":"999","type":"page","title":"Secret","space":{"key":"OTHER"}}`)
		case "/rest/api/content/801":
			_, _ = fmt.Fprint(w, `{"id":"801","type":"attachment","title":"Service-sequence","space":{"key":"APP"},"container":{"id":"800"},"metadata":{"mediaType":"application/octet-stream"},"extensions":{"fileSize":55}}`)
		case "/rest/api/content/802":
			_, _ = fmt.Fprint(w, `{"id":"802","type":"attachment","title":"other-page.mmd","space":{"key":"APP"},"container":{"id":"111111"},"extensions":{"fileSize":10}}`)
		case "/rest/api/content/803":
			_, _ = fmt.Fprint(w, `{"id":"803","type":"attachment","title":"secret.txt","space":{"key":"APP"},"container":{"id":"800"},"extensions":{"fileSize":40}}`)
		case "/download/attachments/800/Service-sequence":
			if r.Header.Get("Authorization") != "Bearer "+fixtureToken {
				t.Errorf("missing Bearer auth on Confluence DC download")
			}
			_, _ = fmt.Fprint(w, mermaidSrc)
		case "/download/attachments/800/secret.txt":
			_, _ = fmt.Fprint(w, "reflected "+fixtureToken)
		default:
			http.NotFound(w, r)
		}
	})
	mustConnect(t, s, confluence, login)

	sessionDir := t.TempDir()
	dl, err := s.DownloadConfluenceAttachment(t.Context(), "800", "801", sessionDir)
	if err != nil {
		t.Fatalf("DownloadConfluenceAttachment: %v", err)
	}
	if dl.PageID != "800" || dl.AttachmentID != "801" || dl.Filename != "Service-sequence" {
		t.Fatalf("unexpected metadata: %+v", dl)
	}
	if !strings.HasPrefix(dl.Path, filepath.Join(sessionDir, "uploads", "confluence-attachments")+string(os.PathSeparator)) {
		t.Fatalf("path escaped uploads/confluence-attachments: %s", dl.Path)
	}
	raw, err := os.ReadFile(dl.Path)
	if err != nil || string(raw) != mermaidSrc {
		t.Fatalf("downloaded file mismatch: %q, %v", string(raw), err)
	}

	// Out-of-scope page must fail.
	if _, err := s.DownloadConfluenceAttachment(t.Context(), "999", "801", sessionDir); err == nil {
		t.Fatal("expected out-of-scope Confluence page download to fail")
	}
	// Attachment belonging to a different page must fail.
	if _, err := s.DownloadConfluenceAttachment(t.Context(), "800", "802", sessionDir); err == nil {
		t.Fatal("expected mismatched container attachment download to fail")
	}
	// Credential reflection inside attachment body must fail.
	if _, err := s.DownloadConfluenceAttachment(t.Context(), "800", "803", sessionDir); err == nil {
		t.Fatal("expected credential reflection in Confluence attachment to fail")
	}
}

func TestDownloadConfluenceAttachmentCloudRedirectStripsCredentials(t *testing.T) {
	const xmlDiagram = `<mxfile><diagram name="Arch"></diagram></mxfile>`
	var sawRedirectAuth bool
	var baseURL string
	s, login := serviceFor(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/wiki/rest/api/user/current":
			_, _ = fmt.Fprint(w, `{"accountId":"acc-1","displayName":"Cloud User"}`)
		case "/wiki/api/v2/pages/70":
			_, _ = fmt.Fprint(w, `{"id":"70","spaceId":"45","title":"Arch"}`)
		case "/wiki/api/v2/pages/71":
			_, _ = fmt.Fprint(w, `{"id":"71","spaceId":"46","title":"Private"}`)
		case "/wiki/api/v2/spaces/45":
			_, _ = fmt.Fprint(w, `{"key":"APP"}`)
		case "/wiki/api/v2/spaces/46":
			_, _ = fmt.Fprint(w, `{"key":"OTHER"}`)
		case "/wiki/api/v2/attachments/att101":
			_, _ = fmt.Fprint(w, `{"id":"att101","pageId":"70","title":"arch.drawio","mediaType":"application/vnd.jgraph.mxfile","fileSize":47}`)
		case "/wiki/api/v2/attachments/att102":
			_, _ = fmt.Fprint(w, `{"id":"att102","pageId":"70","title":"evil.drawio","mediaType":"application/octet-stream","fileSize":10}`)
		case "/wiki/api/v2/attachments/att103":
			_, _ = fmt.Fprint(w, `{"id":"att103","pageId":"999","title":"wrong-page.drawio","mediaType":"application/octet-stream","fileSize":10}`)
		case "/wiki/rest/api/content/70/child/attachment/att101/download":
			if _, _, ok := r.BasicAuth(); !ok {
				t.Error("expected basic auth on Cloud Confluence download endpoint")
			}
			w.Header().Set("Location", baseURL+"/media/att101?sig=ok")
			w.WriteHeader(http.StatusSeeOther)
		case "/wiki/rest/api/content/70/child/attachment/att102/download":
			w.Header().Set("Location", "https://evil.example.invalid/steal")
			w.WriteHeader(http.StatusSeeOther)
		case "/media/att101":
			if r.Header.Get("Authorization") != "" {
				sawRedirectAuth = true
			}
			_, _ = fmt.Fprint(w, xmlDiagram)
		default:
			http.NotFound(w, r)
		}
	})
	baseURL = login.BaseURL
	login.Edition = cloud
	login.Email = "user@example.org"
	mustConnect(t, s, confluence, login)

	sessionDir := t.TempDir()
	dl, err := s.DownloadConfluenceAttachment(t.Context(), "70", "att101", sessionDir)
	if err != nil {
		t.Fatalf("Cloud DownloadConfluenceAttachment: %v", err)
	}
	if sawRedirectAuth {
		t.Fatal("Authorization header leaked to pre-signed Cloud redirect target")
	}
	raw, err := os.ReadFile(dl.Path)
	if err != nil || string(raw) != xmlDiagram {
		t.Fatalf("cloud downloaded content = %q, err=%v", string(raw), err)
	}
	// Untrusted redirect host, out-of-scope page, and mismatched pageId must be rejected.
	for _, tc := range []struct {
		pageID, attID, label string
	}{
		{"70", "att102", "untrusted Cloud media redirect host"},
		{"71", "att101", "out-of-scope Cloud Confluence space"},
		{"70", "att103", "mismatched Cloud attachment pageId"},
	} {
		if _, err := s.DownloadConfluenceAttachment(t.Context(), tc.pageID, tc.attID, sessionDir); err == nil {
			t.Errorf("expected error for %s", tc.label)
		}
	}
}

func TestConfluenceHeadingsSectionConsistencyAndEdgeCases(t *testing.T) {
	const storage = `<p>Before</p></root><p>After</p>` +
		`<h1><ac:structured-macro ac:name="anchor"><ac:parameter ac:name="id">sec-1</ac:parameter></ac:structured-macro><em>GET</em> <a href="https://example.test">Users</a></h1>` +
		`<ul><li><p>First para</p><p>Second para</p></li></ul>` +
		`<table><tbody><tr><td><h2>Table Heading</h2></td></tr></tbody></table>` +
		`<ac:structured-macro ac:name="info"><ac:rich-text-body><h3>Callout Note</h3><p>Details</p></ac:rich-text-body></ac:structured-macro>` +
		`<ac:structured-macro ac:name="drawio"><ac:parameter ac:name="simple">0</ac:parameter></ac:structured-macro>` +
		"<p>```inline```</p>" +
		`<h2><ac:link><ri:page ri:content-title="[DP] API" /><ac:plain-text-link-body><![CDATA[[DP] API]]></ac:plain-text-link-body></ac:link> Overview</h2>` +
		`<p>Overview body</p>`

	md, headings, ok := renderConfluenceMarkdown(storage)
	if !ok {
		t.Fatal("renderConfluenceMarkdown failed")
	}
	if !strings.Contains(md, "Before") || !strings.Contains(md, "After") {
		t.Fatalf("stray </root> discarded content:\n%s", md)
	}
	if !strings.Contains(md, "- First para\n  Second para") || strings.Contains(md, "\n    Second para") {
		t.Fatalf("multi-paragraph list item indentation broken:\n%s", md)
	}
	if !strings.Contains(md, "[drawio diagram: unnamed]") {
		t.Fatalf("drawio simple flag misread as diagram name:\n%s", md)
	}
	if len(headings) != 2 || headings[0] != "# GET Users" || headings[1] != "## [DP] API Overview" {
		t.Fatalf("headings = %#v, want [\"# GET Users\", \"## [DP] API Overview\"]", headings)
	}
	// Every heading reported in item.Headings must be selectable both verbatim
	// (with leading #) and by plain heading text.
	for _, query := range []string{"GET Users", "# GET Users", "[DP] API Overview", "## [DP] API Overview"} {
		sec, found := extractMarkdownSection(md, query)
		if !found || sec == "" {
			t.Errorf("extractMarkdownSection(%q) failed on:\n%s", query, md)
		}
	}
	// Punctuation-only non-empty section query must report not-found instead of
	// returning the full document.
	for _, query := range []string{"***", "~~", "`"} {
		if _, found := extractMarkdownSection(md, query); found {
			t.Errorf("extractMarkdownSection(%q) unexpectedly matched", query)
		}
	}
}

func TestSmartChunkBoundaryPreservesTagsAndLines(t *testing.T) {
	// Construct content slightly over budget with clean paragraph/line boundaries in the last 25%.
	para1 := strings.Repeat("a", 900)
	para2 := strings.Repeat("b", 200)
	full := para1 + "\n\n" + para2
	cut := smartCutOffset(full, 1000)
	if full[:cut] != para1+"\n\n" || full[cut:] != para2 {
		t.Fatalf("smartCutOffset split mid-paragraph: cut=%d left=%d right=%d", cut, len(full[:cut]), len(full[cut:]))
	}

	// XML tag boundary check when no newlines exist.
	xmlPart1 := strings.Repeat("<p>hello</p>", 80) // 960 bytes
	xmlPart2 := `<td class="highlight-#fffae6">end</td>`
	xmlFull := xmlPart1 + xmlPart2
	xmlCut := smartCutOffset(xmlFull, 980)
	if !strings.HasSuffix(xmlFull[:xmlCut], ">") {
		t.Fatalf("smartCutOffset tore XML tag: %q", xmlFull[:xmlCut][len(xmlFull[:xmlCut])-20:])
	}
	if xmlFull[:xmlCut]+xmlFull[xmlCut:] != xmlFull {
		t.Fatal("smartCutOffset lost bytes")
	}
}
