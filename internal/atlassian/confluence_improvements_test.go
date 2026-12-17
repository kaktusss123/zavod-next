package atlassian

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"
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

	doc := renderConfluenceMarkdown(storage)
	if !doc.ok {
		t.Fatal("renderConfluenceMarkdown failed")
	}
	md, headings := doc.markdown, doc.headings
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
		sec, _, err := doc.extractSection(query)
		if err != nil || sec == "" {
			t.Errorf("extractSection(%q) failed (%v) on:\n%s", query, err, md)
		}
	}
	// Punctuation-only non-empty section query must report not-found instead of
	// returning the full document.
	for _, query := range []string{"***", "~~", "`"} {
		if _, _, err := doc.extractSection(query); err == nil {
			t.Errorf("extractSection(%q) unexpectedly matched", query)
		}
	}
}

func TestConfluenceStructuralSectionsAndDisambiguation(t *testing.T) {
	// Plain paragraph lines starting with '#', unpaired triple backticks in a
	// paragraph, code-block comments, and headings nested inside tables,
	// blockquotes, lists, or callout macros must never create or split sections.
	const proseAndNested = `<h1>Setup</h1>` +
		`<p># comment</p>` +
		`<p>Run tests</p>` +
		`<p>` + "```" + `</p>` +
		`<ac:structured-macro ac:name="code"><ac:parameter ac:name="language">bash</ac:parameter><ac:plain-text-body><![CDATA[# bash comment
echo ready]]></ac:plain-text-body></ac:structured-macro>` +
		`<table><tbody><tr><td><h2>Table Heading</h2></td></tr></tbody></table>` +
		`<ac:structured-macro ac:name="info"><ac:rich-text-body><h3>Info Heading</h3><p>Note</p></ac:rich-text-body></ac:structured-macro>` +
		`<blockquote><h2>Quote Heading</h2></blockquote>` +
		`<ul><li><h2>List Heading</h2></li></ul>` +
		`<ac:layout><ac:layout-section><ac:layout-cell><h1>End</h1><p>Final step</p></ac:layout-cell></ac:layout-section></ac:layout>`

	doc := renderConfluenceMarkdown(proseAndNested)
	if !doc.ok {
		t.Fatal("renderConfluenceMarkdown failed")
	}
	if len(doc.headings) != 2 || doc.headings[0] != "# Setup" || doc.headings[1] != "# End" {
		t.Fatalf("headings = %#v, want [\"# Setup\", \"# End\"]", doc.headings)
	}
	setupSec, setupKey, err := doc.extractSection("Setup")
	if err != nil {
		t.Fatalf("extractSection(Setup): %v", err)
	}
	if setupKey != "Setup" {
		t.Fatalf("setupKey = %q, want Setup", setupKey)
	}
	for _, want := range []string{"# Setup", "# comment", "Run tests", "# bash comment", "echo ready"} {
		if !strings.Contains(setupSec, want) {
			t.Errorf("Setup section missing %q:\n%s", want, setupSec)
		}
	}
	if strings.Contains(setupSec, "# End") || strings.Contains(setupSec, "Final step") {
		t.Fatalf("Setup section leaked End:\n%s", setupSec)
	}
	endSec, endKey, err := doc.extractSection("End")
	if err != nil || endKey != "End" || !strings.Contains(endSec, "Final step") || strings.Contains(endSec, "Run tests") {
		t.Fatalf("End section mismatch: key=%q err=%v\n%s", endKey, err, endSec)
	}

	// Duplicate section names under distinct parents must fail with an explicit
	// ambiguity error listing ancestor paths, and allow selecting either parent.
	const duplicateParents = `<h1>Parent A</h1><h2>Response</h2><p>Body A</p>` +
		`<h1>Parent B</h1><h2>Response</h2><p>Body B</p>` +
		`<h1>Input &gt; Output</h1><p>Arrow title body</p>`
	dupDoc := renderConfluenceMarkdown(duplicateParents)
	if !dupDoc.ok {
		t.Fatal("renderConfluenceMarkdown(duplicateParents) failed")
	}
	_, _, err = dupDoc.extractSection("Response")
	if err == nil || !strings.Contains(err.Error(), `"Parent A > Response"`) || !strings.Contains(err.Error(), `"Parent B > Response"`) {
		t.Fatalf("expected ambiguity error with parent paths, got: %v", err)
	}
	if strings.Contains(err.Error(), "[1]") || strings.Contains(err.Error(), "[2]") {
		t.Fatalf("distinct parent paths must not append ordinals: %v", err)
	}
	if _, _, err := dupDoc.extractSection("Response [1]"); err == nil {
		t.Fatal("distinct parent paths must not accept [1] ordinal suffix")
	}
	secA, keyA, err := dupDoc.extractSection("Parent A > Response")
	if err != nil || keyA != "Parent A > Response" || !strings.Contains(secA, "Body A") || strings.Contains(secA, "Body B") {
		t.Fatalf("Parent A > Response: key=%q err=%v\n%s", keyA, err, secA)
	}
	secB, keyB, err := dupDoc.extractSection("Parent B > Response")
	if err != nil || keyB != "Parent B > Response" || !strings.Contains(secB, "Body B") || strings.Contains(secB, "Body A") {
		t.Fatalf("Parent B > Response: key=%q err=%v\n%s", keyB, err, secB)
	}
	// A heading whose literal title contains '>' must still match directly.
	arrowSec, arrowKey, err := dupDoc.extractSection("Input > Output")
	if err != nil || arrowKey != "Input > Output" || !strings.Contains(arrowSec, "Arrow title body") {
		t.Fatalf("title containing '>' failed: key=%q err=%v\n%s", arrowKey, err, arrowSec)
	}

	// Sections sharing the exact same ancestor path append and accept [1]/[2].
	const identicalPaths = `<h1>API</h1><h2>Response</h2><p>First payload</p><h2>Response</h2><p>Second payload</p>`
	idDoc := renderConfluenceMarkdown(identicalPaths)
	if !idDoc.ok {
		t.Fatal("renderConfluenceMarkdown(identicalPaths) failed")
	}
	for _, ambig := range []string{"Response", "API > Response"} {
		_, _, err := idDoc.extractSection(ambig)
		if err == nil || !strings.Contains(err.Error(), `"API > Response [1]"`) || !strings.Contains(err.Error(), `"API > Response [2]"`) {
			t.Fatalf("extractSection(%q) err = %v, want [1]/[2] ambiguity error", ambig, err)
		}
	}
	firstSec, firstKey, err := idDoc.extractSection("API > Response [1]")
	if err != nil || firstKey != "API > Response [1]" || !strings.Contains(firstSec, "First payload") || strings.Contains(firstSec, "Second payload") {
		t.Fatalf("API > Response [1]: key=%q err=%v\n%s", firstKey, err, firstSec)
	}
	secondSec, secondKey, err := idDoc.extractSection("API > Response [2]")
	if err != nil || secondKey != "API > Response [2]" || !strings.Contains(secondSec, "Second payload") || strings.Contains(secondSec, "First payload") {
		t.Fatalf("API > Response [2]: key=%q err=%v\n%s", secondKey, err, secondSec)
	}

	// Unparseable storage XML must fail section queries explicitly instead of
	// falling back to slicing raw XML.
	const brokenXML = "<![CDATA[unclosed # Setup"
	if brokenDoc := renderConfluenceMarkdown(brokenXML); brokenDoc.ok {
		t.Fatalf("expected unparseable XML fixture to fail rendering, got ok=true md=%q", brokenDoc.markdown)
	}
	s, login := serviceFor(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/api/user/current":
			_, _ = fmt.Fprint(w, `{"username":"reader"}`)
		case "/rest/api/content/501":
			_, _ = fmt.Fprintf(w, `{"id":"501","type":"page","title":"Broken XML","space":{"key":"APP"},"version":{"number":1},"body":{"storage":{"value":%q}}}`, brokenXML)
		case "/rest/api/content/501/child/attachment":
			_, _ = fmt.Fprint(w, `{"results":[]}`)
		default:
			http.NotFound(w, r)
		}
	})
	mustConnect(t, s, confluence, login)
	if _, err := s.Query(t.Context(), Query{Operation: ConfluencePage, PageID: "501", Section: "Setup"}); err == nil || !strings.Contains(err.Error(), "could not be rendered") {
		t.Fatalf("expected explicit render error for section query on broken XML, got: %v", err)
	}
}

func TestConfluenceContinuationResilientToAttachmentFailureAndGuards(t *testing.T) {
	for _, edition := range []string{cloud, datacenter} {
		t.Run(edition, func(t *testing.T) {
			prefix := ""
			if edition == cloud {
				prefix = "/wiki"
			}
			body40K := strings.Repeat("a", 40000)
			var (
				storageText  atomic.Value
				pageVersion  atomic.Int32
				attStatus    atomic.Int32
				attCalls     atomic.Int32
				pageSpaceKey atomic.Value
			)
			storageText.Store("<p>" + body40K + "</p>")
			pageVersion.Store(3)
			attStatus.Store(http.StatusOK)
			pageSpaceKey.Store("APP")

			s, login := serviceFor(t, func(w http.ResponseWriter, r *http.Request) {
				switch strings.TrimPrefix(r.URL.Path, prefix) {
				case "/rest/api/user/current":
					_, _ = fmt.Fprint(w, `{"accountId":"acc-1","username":"reader"}`)
				case "/api/v2/spaces/14":
					_, _ = fmt.Fprintf(w, `{"key":%q}`, pageSpaceKey.Load().(string))
				case "/api/v2/pages/600", "/rest/api/content/600":
					_, _ = fmt.Fprintf(w, `{"id":"600","type":"page","spaceId":"14","title":"Long Guide","space":{"key":%q},"version":{"number":%d},"body":{"storage":{"value":%q}}}`, pageSpaceKey.Load().(string), pageVersion.Load(), storageText.Load().(string))
				case "/api/v2/pages/600/attachments", "/rest/api/content/600/child/attachment":
					attCalls.Add(1)
					if code := int(attStatus.Load()); code != http.StatusOK {
						w.WriteHeader(code)
						return
					}
					if edition == cloud {
						_, _ = fmt.Fprint(w, `{"results":[{"id":"att901","title":"spec.pdf","mediaType":"application/pdf","fileSize":128}]}`)
					} else {
						_, _ = fmt.Fprint(w, `{"results":[{"id":"901","title":"spec.pdf","extensions":{"fileSize":128}}]}`)
					}
				default:
					http.NotFound(w, r)
				}
			})
			login.Edition = edition
			if edition == cloud {
				login.Email = "user@example.org"
			}
			mustConnect(t, s, confluence, login)

			// Chunk 1 succeeds with attachments populated; chunk 2 succeeds even when
			// /attachments returns HTTP 500 and must skip calling /attachments altogether.
			first := mustQuery(t, s, Query{Operation: ConfluencePage, PageID: "600"})
			if first.NextCursor == "" || len(first.Items[0].Body) != maxChunk {
				t.Fatalf("unexpected chunk 1: len=%d cursor=%q", len(first.Items[0].Body), first.NextCursor)
			}
			if len(first.Items[0].Attachments) != 1 || first.Items[0].AttachmentsUnavailable {
				t.Fatalf("chunk 1 attachments = %+v unavailable=%v", first.Items[0].Attachments, first.Items[0].AttachmentsUnavailable)
			}
			callsAfterChunk1 := attCalls.Load()

			attStatus.Store(http.StatusInternalServerError)
			second := mustQuery(t, s, Query{Operation: ConfluencePage, PageID: "600", Cursor: first.NextCursor})
			if second.NextCursor != "" {
				t.Fatalf("expected final chunk, got cursor %q", second.NextCursor)
			}
			if got := first.Items[0].Body + second.Items[0].Body; got != body40K {
				t.Fatalf("reassembled len=%d, want %d", len(got), len(body40K))
			}
			if attCalls.Load() != callsAfterChunk1 {
				t.Fatalf("continuation called attachments endpoint %d extra times, want 0", attCalls.Load()-callsAfterChunk1)
			}
			if len(second.Items[0].Attachments) != 0 || second.Items[0].AttachmentsUnavailable || len(second.Items[0].Headings) != 0 {
				t.Fatalf("continuation should omit list metadata: %+v", second.Items[0])
			}

			// Repeating the same cursor on unchanged content is idempotent.
			secondRepeat := mustQuery(t, s, Query{Operation: ConfluencePage, PageID: "600", Cursor: first.NextCursor})
			if secondRepeat.Items[0].Body != second.Items[0].Body || secondRepeat.NextCursor != second.NextCursor {
				t.Fatalf("repeated cursor returned different result")
			}

			// Chunk 1 with HTTP 500 on /attachments succeeds and reports AttachmentsUnavailable=true.
			degraded := mustQuery(t, s, Query{Operation: ConfluencePage, PageID: "600"})
			if !degraded.Items[0].AttachmentsUnavailable || len(degraded.Items[0].Attachments) != 0 {
				t.Fatalf("chunk 1 HTTP 500 attachmentsUnavailable=%v attachments=%+v, want true/empty", degraded.Items[0].AttachmentsUnavailable, degraded.Items[0].Attachments)
			}
			degradedNext := mustQuery(t, s, Query{Operation: ConfluencePage, PageID: "600", Cursor: degraded.NextCursor})
			if degraded.Items[0].Body+degradedNext.Items[0].Body != body40K {
				t.Fatal("degraded chunk 1 could not continue cleanly")
			}

			// Switching format with an existing markdown cursor must be rejected.
			if _, err := s.Query(t.Context(), Query{Operation: ConfluencePage, PageID: "600", Format: "storage", Cursor: first.NextCursor}); !errors.Is(err, errChanged) {
				t.Fatalf("format change with old cursor err = %v, want errChanged", err)
			}

			// Switching section with an existing cursor must be rejected even if body text matches.
			sameSectionBody := strings.Repeat("s", 35000)
			storageText.Store("<h1>Sec A</h1><p>" + sameSectionBody + "</p><h1>Sec B</h1><p>" + sameSectionBody + "</p>")
			secA1 := mustQuery(t, s, Query{Operation: ConfluencePage, PageID: "600", Section: "Sec A"})
			if secA1.NextCursor == "" {
				t.Fatal("expected Sec A to require continuation")
			}
			if _, err := s.Query(t.Context(), Query{Operation: ConfluencePage, PageID: "600", Section: "Sec B", Cursor: secA1.NextCursor}); !errors.Is(err, errChanged) {
				t.Fatalf("section change with old cursor err = %v, want errChanged", err)
			}
			if _, err := s.Query(t.Context(), Query{Operation: ConfluencePage, PageID: "600", Cursor: secA1.NextCursor}); !errors.Is(err, errChanged) {
				t.Fatalf("clearing section with old cursor err = %v, want errChanged", err)
			}

			// Text change with same version number must block old cursor.
			storageText.Store("<h1>Sec A</h1><p>" + sameSectionBody + "X</p><h1>Sec B</h1><p>" + sameSectionBody + "</p>")
			if _, err := s.Query(t.Context(), Query{Operation: ConfluencePage, PageID: "600", Section: "Sec A", Cursor: secA1.NextCursor}); !errors.Is(err, errChanged) {
				t.Fatalf("text edit with old cursor err = %v, want errChanged", err)
			}

			// Version bump with unchanged text must block old cursor.
			storageText.Store("<h1>Sec A</h1><p>" + sameSectionBody + "</p><h1>Sec B</h1><p>" + sameSectionBody + "</p>")
			pageVersion.Add(1)
			if _, err := s.Query(t.Context(), Query{Operation: ConfluencePage, PageID: "600", Section: "Sec A", Cursor: secA1.NextCursor}); !errors.Is(err, errChanged) {
				t.Fatalf("version change with old cursor err = %v, want errChanged", err)
			}

			// Moving page out of allowed scope and disconnecting must block old cursor.
			fresh := mustQuery(t, s, Query{Operation: ConfluencePage, PageID: "600", Section: "Sec A"})
			pageSpaceKey.Store("OTHER")
			if _, err := s.Query(t.Context(), Query{Operation: ConfluencePage, PageID: "600", Section: "Sec A", Cursor: fresh.NextCursor}); !errors.Is(err, errUnavailable) {
				t.Fatalf("out-of-scope continuation err = %v, want errUnavailable", err)
			}
			pageSpaceKey.Store("APP")
			if err := s.Disconnect(confluence); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Query(t.Context(), Query{Operation: ConfluencePage, PageID: "600", Section: "Sec A", Cursor: fresh.NextCursor}); !errors.Is(err, errRevoked) {
				t.Fatalf("revoked continuation err = %v, want errRevoked", err)
			}
		})
	}
}

func TestResponseSizeLimitsEscapingUTF8AndHeadingsCap(t *testing.T) {
	// smartCutOffset must never split a multi-byte UTF-8 rune when budget is
	// smaller than the leading rune or non-positive.
	for _, tc := range []struct {
		body   string
		budget int
		want   int
	}{
		{"🚀hello", 0, 0},
		{"🚀hello", -1, 0},
		{"🚀hello", 1, 0},
		{"🚀hello", 2, 0},
		{"🚀hello", 3, 0},
		{"🚀hello", 4, 4},
		{"Привет", 1, 0},
		{"Привет", 3, 2},
		{"Привет", 4, 4},
	} {
		got := smartCutOffset(tc.body, tc.budget)
		if got != tc.want || !utf8.ValidString(tc.body[:got]) || !utf8.ValidString(tc.body[got:]) {
			t.Errorf("smartCutOffset(%q, %d) = %d (want %d), valid=%v/%v", tc.body, tc.budget, got, tc.want, utf8.ValidString(tc.body[:got]), utf8.ValidString(tc.body[got:]))
		}
	}

	// Build test fixtures:
	// 1) 28,000 '&' characters (expands 6x to >168 KB in JSON)
	// 2) Heavy '&' mixed with Cyrillic and 4-byte emoji right at JSON cut boundaries
	// 3) 1,050 headings to verify Headings cap + full in-memory section extraction
	// 4) Short page
	// 5) Impossible-to-fit metadata (Title > maxResultBytes)
	amps28k := strings.Repeat("&", 28000)
	mixedUTF8 := strings.Repeat("&", 27000) + strings.Repeat("Я🚀", 500) + strings.Repeat("<", 6000)
	var manyHeadings strings.Builder
	for i := 1; i <= 1050; i++ {
		fmt.Fprintf(&manyHeadings, "<h2>Section %04d</h2><p>Body for section %04d</p>", i, i)
	}
	var wideHeadings strings.Builder
	for i := 1; i <= 20; i++ {
		fmt.Fprintf(&wideHeadings, "<h2>Wide %02d %s</h2><p>Item %02d</p>", i, strings.Repeat("H", 1500), i)
	}
	hugeTitle := strings.Repeat("T", maxResultBytes)
	// Tight title leaves just enough room for metadata alone, but not 1 rune + cursor.
	tightTitle := strings.Repeat("M", maxResultBytes-140)

	s, login := serviceFor(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/api/user/current":
			_, _ = fmt.Fprint(w, `{"username":"reader"}`)
		case "/rest/api/content/701":
			_, _ = fmt.Fprintf(w, `{"id":"701","type":"page","title":"Amps","space":{"key":"APP"},"version":{"number":1},"body":{"storage":{"value":%q}}}`, amps28k)
		case "/rest/api/content/702":
			_, _ = fmt.Fprintf(w, `{"id":"702","type":"page","title":"UTF8","space":{"key":"APP"},"version":{"number":1},"body":{"storage":{"value":%q}}}`, mixedUTF8)
		case "/rest/api/content/703":
			_, _ = fmt.Fprintf(w, `{"id":"703","type":"page","title":"Many Headings","space":{"key":"APP"},"version":{"number":1},"body":{"storage":{"value":%q}}}`, manyHeadings.String())
		case "/rest/api/content/704":
			_, _ = fmt.Fprint(w, `{"id":"704","type":"page","title":"Short","space":{"key":"APP"},"version":{"number":1},"body":{"storage":{"value":"<p>Hello world</p>"}}}`)
		case "/rest/api/content/705":
			_, _ = fmt.Fprintf(w, `{"id":"705","type":"page","title":%q,"space":{"key":"APP"},"version":{"number":1},"body":{"storage":{"value":"<p>Body</p>"}}}`, hugeTitle)
		case "/rest/api/content/706":
			_, _ = fmt.Fprintf(w, `{"id":"706","type":"page","title":%q,"space":{"key":"APP"},"version":{"number":1},"body":{"storage":{"value":"<p>🚀hello</p>"}}}`, tightTitle)
		case "/rest/api/content/707":
			_, _ = fmt.Fprintf(w, `{"id":"707","type":"page","title":"Wide Headings","space":{"key":"APP"},"version":{"number":1},"body":{"storage":{"value":%q}}}`, wideHeadings.String())
		case "/rest/api/content/701/child/attachment",
			"/rest/api/content/702/child/attachment",
			"/rest/api/content/703/child/attachment",
			"/rest/api/content/704/child/attachment",
			"/rest/api/content/705/child/attachment",
			"/rest/api/content/706/child/attachment",
			"/rest/api/content/707/child/attachment":
			_, _ = fmt.Fprint(w, `{"results":[]}`)
		default:
			http.NotFound(w, r)
		}
	})
	mustConnect(t, s, confluence, login)

	readAll := func(t *testing.T, base Query) (string, Result, int) {
		t.Helper()
		q := base
		var (
			buf        strings.Builder
			firstRes   Result
			chunks     int
			prevOffset = -1
		)
		for range 20 {
			res := mustQuery(t, s, q)
			raw, err := json.Marshal(res)
			if err != nil {
				t.Fatalf("json.Marshal: %v", err)
			}
			if len(raw) > maxResultBytes {
				t.Fatalf("chunk %d JSON size = %d, exceeds %d", chunks+1, len(raw), maxResultBytes)
			}
			if !utf8.ValidString(res.Items[0].Body) {
				t.Fatalf("chunk %d produced invalid UTF-8", chunks+1)
			}
			if chunks == 0 {
				firstRes = res
			}
			buf.WriteString(res.Items[0].Body)
			chunks++
			if res.NextCursor == "" {
				return buf.String(), firstRes, chunks
			}
			nextPos, err := (Query{Cursor: res.NextCursor}).position()
			if err != nil {
				t.Fatalf("invalid nextCursor %q: %v", res.NextCursor, err)
			}
			if nextPos.Offset <= prevOffset {
				t.Fatalf("cursor did not strictly advance: prev=%d next=%d", prevOffset, nextPos.Offset)
			}
			prevOffset = nextPos.Offset
			q.Cursor = res.NextCursor
		}
		t.Fatalf("pagination did not terminate after 20 chunks")
		return "", Result{}, 0
	}

	// 1. 28,000 '&' characters in storage format must split across >=2 chunks
	// and reassemble identically with every serialized response <= 163,840 bytes.
	gotAmps, _, ampChunks := readAll(t, Query{Operation: ConfluencePage, PageID: "701", Format: "storage"})
	if gotAmps != amps28k || ampChunks < 2 {
		t.Fatalf("amps reassembly mismatch: len=%d/%d chunks=%d", len(gotAmps), len(amps28k), ampChunks)
	}

	// 2. Cyrillic + 4-byte emoji on JSON-escaped cut boundaries.
	gotUTF8, _, utf8Chunks := readAll(t, Query{Operation: ConfluencePage, PageID: "702", Format: "storage"})
	if gotUTF8 != mixedUTF8 || utf8Chunks < 2 {
		t.Fatalf("mixed UTF-8 reassembly mismatch: len=%d/%d chunks=%d", len(gotUTF8), len(mixedUTF8), utf8Chunks)
	}

	// 3. 1,050 headings must be capped cleanly while section lookup still reaches
	// heading #1050 in memory.
	fullMany, firstMany, manyChunks := readAll(t, Query{Operation: ConfluencePage, PageID: "703"})
	if len(firstMany.Items[0].Headings) != maxHeadings || firstMany.Items[0].HeadingsTotal != 1050 || !firstMany.Items[0].HeadingsTruncated {
		t.Fatalf("headings cap mismatch: len=%d total=%d truncated=%v", len(firstMany.Items[0].Headings), firstMany.Items[0].HeadingsTotal, firstMany.Items[0].HeadingsTruncated)
	}
	if !strings.Contains(fullMany, "## Section 1050") || manyChunks < 2 {
		t.Fatalf("1,050-heading page did not paginate cleanly (chunks=%d)", manyChunks)
	}
	lastSec := mustQuery(t, s, Query{Operation: ConfluencePage, PageID: "703", Section: "Section 1050"})
	if !strings.Contains(lastSec.Items[0].Body, "Body for section 1050") || strings.Contains(lastSec.Items[0].Body, "Section 1049") {
		t.Fatalf("section 1050 lookup failed: %q", lastSec.Items[0].Body)
	}

	// 4. Short page returns in one chunk with no cursor.
	shortRes := mustQuery(t, s, Query{Operation: ConfluencePage, PageID: "704"})
	if shortRes.NextCursor != "" || shortRes.Items[0].Body != "Hello world" {
		t.Fatalf("short page mismatch: %+v", shortRes)
	}

	// 5. Impossible-to-fit metadata (both exceeding limit outright and leaving
	// insufficient room for even 1 rune + cursor) returns a terminal error.
	for _, pageID := range []string{"705", "706"} {
		if _, err := s.Query(t.Context(), Query{Operation: ConfluencePage, PageID: pageID}); !errors.Is(err, errResultTooLarge) {
			t.Fatalf("page %s huge metadata err = %v, want errResultTooLarge", pageID, err)
		}
	}

	// 6. Byte ceiling on headings caps wide headings below 200 items while
	// preserving full in-memory section lookup.
	wideRes := mustQuery(t, s, Query{Operation: ConfluencePage, PageID: "707"})
	if len(wideRes.Items[0].Headings) == 0 || len(wideRes.Items[0].Headings) >= 20 || wideRes.Items[0].HeadingsTotal != 20 || !wideRes.Items[0].HeadingsTruncated {
		t.Fatalf("wide headings cap mismatch: len=%d total=%d truncated=%v", len(wideRes.Items[0].Headings), wideRes.Items[0].HeadingsTotal, wideRes.Items[0].HeadingsTruncated)
	}
	wideSec := mustQuery(t, s, Query{Operation: ConfluencePage, PageID: "707", Section: "Wide 20"})
	if !strings.Contains(wideSec.Items[0].Body, "Item 20") {
		t.Fatalf("wide heading #20 section lookup failed: %q", wideSec.Items[0].Body)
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

func TestConfluenceAmbiguousRootAndSuffixSectionsRemainSelectable(t *testing.T) {
	// 1. Root section sharing bare title with a nested section.
	docRoot := renderConfluenceMarkdown(`<h1>Response</h1><p>Top-level body</p><h1>API</h1><h2>Response</h2><p>Nested API body</p>`)
	if _, _, err := docRoot.extractSection("Response"); err == nil || !strings.Contains(err.Error(), `"Response [1]"`) || !strings.Contains(err.Error(), `"API > Response"`) {
		t.Fatalf("expected ambiguity error with selectable labels, got %v", err)
	}
	bodyTop, keyTop, err := docRoot.extractSection("Response [1]")
	if err != nil || !strings.Contains(bodyTop, "Top-level body") || strings.Contains(bodyTop, "Nested API body") || keyTop != "Response [1]" {
		t.Fatalf("Response [1] = (%q, %q, %v)", bodyTop, keyTop, err)
	}
	bodyNested, keyNested, err := docRoot.extractSection("API > Response")
	if err != nil || !strings.Contains(bodyNested, "Nested API body") || strings.Contains(bodyNested, "Top-level body") || keyNested != "API > Response" {
		t.Fatalf("API > Response = (%q, %q, %v)", bodyNested, keyNested, err)
	}

	// 2. Shorter full path that is a suffix of a deeper path.
	docSuffix := renderConfluenceMarkdown(`<h1>API</h1><h2>Setup</h2><p>Short path body</p><h1>Service</h1><h2>API</h2><h3>Setup</h3><p>Deep path body</p>`)
	if _, _, err := docSuffix.extractSection("Setup"); err == nil || !strings.Contains(err.Error(), `"API > Setup"`) || !strings.Contains(err.Error(), `"Service > API > Setup"`) {
		t.Fatalf("expected ambiguity error for suffix paths, got %v", err)
	}
	bodyShort, keyShort, err := docSuffix.extractSection("API > Setup")
	if err != nil || !strings.Contains(bodyShort, "Short path body") || strings.Contains(bodyShort, "Deep path body") || keyShort != "API > Setup" {
		t.Fatalf("API > Setup = (%q, %q, %v)", bodyShort, keyShort, err)
	}
	bodyDeep, keyDeep, err := docSuffix.extractSection("Service > API > Setup")
	if err != nil || !strings.Contains(bodyDeep, "Deep path body") || strings.Contains(bodyDeep, "Short path body") || keyDeep != "Service > API > Setup" {
		t.Fatalf("Service > API > Setup = (%q, %q, %v)", bodyDeep, keyDeep, err)
	}

	// 3. Root section alongside duplicate nested sections sharing the same title.
	docRootDupNested := renderConfluenceMarkdown(`<h1>Response</h1><p>Root resp</p><h1>API</h1><h2>Response</h2><p>Nested resp 1</p><h2>Response</h2><p>Nested resp 2</p>`)
	if _, _, err := docRootDupNested.extractSection("Response"); err == nil ||
		!strings.Contains(err.Error(), `"Response [1]"`) ||
		!strings.Contains(err.Error(), `"API > Response [1]"`) ||
		!strings.Contains(err.Error(), `"API > Response [2]"`) {
		t.Fatalf("expected ambiguity error with all 3 unique labels, got %v", err)
	}
	for _, tc := range []struct {
		query string
		want  string
	}{
		{"Response [1]", "Root resp"},
		{"API > Response [1]", "Nested resp 1"},
		{"API > Response [2]", "Nested resp 2"},
	} {
		got, key, err := docRootDupNested.extractSection(tc.query)
		if err != nil || !strings.Contains(got, tc.want) || key != tc.query {
			t.Fatalf("extractSection(%q) = (%q, %q, %v), want body containing %q", tc.query, got, key, err, tc.want)
		}
	}

	// 4. Literal '>' in a heading colliding with a nested ancestor path.
	docLiteralGT := renderConfluenceMarkdown(`<h1>A &gt; B</h1><p>Literal gt body</p><h1>A</h1><h2>B</h2><p>Nested AB body</p><h1>C</h1><h2>B</h2><p>Nested CB body</p>`)
	if _, _, err := docLiteralGT.extractSection("B"); err == nil ||
		!strings.Contains(err.Error(), `"A > B [2]"`) ||
		!strings.Contains(err.Error(), `"C > B"`) {
		t.Fatalf("expected ambiguity error distinguishing literal '>' collision, got %v", err)
	}
	for _, tc := range []struct {
		query string
		want  string
	}{
		{"A > B [1]", "Literal gt body"},
		{"A > B [2]", "Nested AB body"},
		{"C > B", "Nested CB body"},
	} {
		got, key, err := docLiteralGT.extractSection(tc.query)
		if err != nil || !strings.Contains(got, tc.want) || key != tc.query {
			t.Fatalf("extractSection(%q) = (%q, %q, %v), want body containing %q", tc.query, got, key, err, tc.want)
		}
	}

	// 5. Literal "[1]" in a heading must not collide with generated disambiguation ordinals.
	docLiteralOrdinal := renderConfluenceMarkdown(
		`<h1>Response [1]</h1><p>Literal ordinal body</p>` +
			`<h1>Response</h1><p>Root body</p>` +
			`<h1>API</h1><h2>Response</h2><p>Nested body</p>` +
			`<h2>Endpoint [1]</h2><p>Literal nested ordinal</p>` +
			`<h2>Endpoint</h2><p>Nested endpoint first</p>` +
			`<h2>Endpoint</h2><p>Nested endpoint second</p>`,
	)
	if _, _, err := docLiteralOrdinal.extractSection("Response"); err == nil ||
		!strings.Contains(err.Error(), `"Response [2]"`) ||
		!strings.Contains(err.Error(), `"API > Response"`) {
		t.Fatalf("expected Response ambiguity to skip literal Response [1], got %v", err)
	}
	if _, _, err := docLiteralOrdinal.extractSection("Endpoint"); err == nil ||
		!strings.Contains(err.Error(), `"API > Endpoint [2]"`) ||
		!strings.Contains(err.Error(), `"API > Endpoint [3]"`) {
		t.Fatalf("expected Endpoint ambiguity to skip literal API > Endpoint [1], got %v", err)
	}
	for _, tc := range []struct {
		query string
		want  string
	}{
		{"Response [1]", "Literal ordinal body"},
		{"Response [2]", "Root body"},
		{"API > Response", "Nested body"},
		{"API > Endpoint [1]", "Literal nested ordinal"},
		{"API > Endpoint [2]", "Nested endpoint first"},
		{"API > Endpoint [3]", "Nested endpoint second"},
	} {
		got, key, err := docLiteralOrdinal.extractSection(tc.query)
		if err != nil || !strings.Contains(got, tc.want) || key != tc.query {
			t.Fatalf("extractSection(%q) = (%q, %q, %v), want body containing %q", tc.query, got, key, err, tc.want)
		}
	}
}
