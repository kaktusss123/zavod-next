package atlassian

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"unicode"
)

type content struct {
	ID, Type, Title, SpaceID string
	Space                    struct{ Key string }
	Version                  struct {
		Number          int
		When, CreatedAt string
	}
	Body struct{ Storage struct{ Value *string } }
}

func (p content) item(c *connection) (Item, error) {
	if !idPattern.MatchString(p.ID) || p.Title == "" || p.Type != "page" {
		return Item{}, errMalformed
	}
	if !c.allows(p.Space.Key) {
		return Item{}, errUnavailable
	}
	updated := p.Version.When
	if updated == "" {
		updated = p.Version.CreatedAt
	}
	return Item{ID: p.ID, Title: p.Title, Space: p.Space.Key, Version: p.Version.Number, Updated: updated, URL: c.site() + "/pages/viewpage.action?pageId=" + p.ID}, nil
}

func (s *Service) searchPages(ctx context.Context, c *connection, cql string, pos cursor) (Result, error) {
	params := url.Values{"cql": {cql}, "expand": {"space,version"}, "limit": {strconv.Itoa(pageSize)}}
	if c.Edition == datacenter {
		params.Set("start", strconv.Itoa(pos.Start))
	} else if pos.Next != "" {
		params.Set("cursor", pos.Next)
	}
	var page struct {
		Results []content
		Links   struct{ Next string } `json:"_links"`
	}
	if err := s.request(ctx, c, "/rest/api/content/search", params, nil, &page); err != nil {
		return Result{}, err
	}
	if page.Results == nil || len(page.Results) > pageSize {
		return Result{}, errMalformed
	}
	res := Result{Items: []Item{}}
	for _, p := range page.Results {
		item, err := p.item(c)
		if err != nil {
			return Result{}, err
		}
		res.Items = append(res.Items, item)
	}
	if page.Links.Next != "" {
		if c.Edition == cloud {
			next, err := url.Parse(page.Links.Next)
			if err != nil {
				return Result{}, errMalformed
			}
			token := next.Query().Get("cursor")
			if token == "" || token == pos.Next || len(token) > 4096 || c.containsCredential(token) {
				return Result{}, errMalformed
			}
			res.NextCursor = cursor{Next: token}.encode()
		} else if len(page.Results) > 0 {
			res.NextCursor = cursor{Start: pos.Start + len(page.Results)}.encode()
		}
	}
	return res, nil
}

func (s *Service) listConfluenceAttachments(ctx context.Context, c *connection, pageID string) ([]Attachment, bool, error) {
	params := url.Values{"limit": {strconv.Itoa(maxLinkedItems)}}
	if c.Edition == cloud {
		var page struct {
			Results []struct {
				ID        string `json:"id"`
				Title     string `json:"title"`
				MediaType string `json:"mediaType"`
				FileSize  int64  `json:"fileSize"`
				CreatedAt string `json:"createdAt"`
			} `json:"results"`
		}
		if err := s.request(ctx, c, "/api/v2/pages/"+pageID+"/attachments", params, nil, &page); err != nil {
			if errors.Is(err, errRevoked) {
				return nil, false, err
			}
			return nil, true, nil
		}
		out := make([]Attachment, 0, min(len(page.Results), maxLinkedItems))
		for _, att := range page.Results {
			if len(out) >= maxLinkedItems {
				break
			}
			name := strings.TrimSpace(att.Title)
			if !confluenceAttachmentIDPattern.MatchString(att.ID) || name == "" {
				continue
			}
			out = append(out, Attachment{
				ID:       att.ID,
				Filename: name,
				MimeType: strings.TrimSpace(att.MediaType),
				Size:     att.FileSize,
				Created:  strings.TrimSpace(att.CreatedAt),
			})
		}
		return out, false, nil
	}

	var page struct {
		Results []struct {
			ID       string `json:"id"`
			Title    string `json:"title"`
			Metadata struct {
				MediaType string `json:"mediaType"`
			} `json:"metadata"`
			Extensions struct {
				MediaType string `json:"mediaType"`
				FileSize  int64  `json:"fileSize"`
			} `json:"extensions"`
			Version struct {
				When string `json:"when"`
				By   struct {
					DisplayName string `json:"displayName"`
				} `json:"by"`
			} `json:"version"`
		} `json:"results"`
	}
	if err := s.request(ctx, c, "/rest/api/content/"+pageID+"/child/attachment", params, nil, &page); err != nil {
		if errors.Is(err, errRevoked) {
			return nil, false, err
		}
		return nil, true, nil
	}
	out := make([]Attachment, 0, min(len(page.Results), maxLinkedItems))
	for _, att := range page.Results {
		if len(out) >= maxLinkedItems {
			break
		}
		name := strings.TrimSpace(att.Title)
		if !confluenceAttachmentIDPattern.MatchString(att.ID) || name == "" {
			continue
		}
		mime := strings.TrimSpace(att.Metadata.MediaType)
		if mime == "" {
			mime = strings.TrimSpace(att.Extensions.MediaType)
		}
		out = append(out, Attachment{
			ID:       att.ID,
			Filename: name,
			MimeType: mime,
			Size:     att.Extensions.FileSize,
			Created:  strings.TrimSpace(att.Version.When),
			Author:   strings.TrimSpace(att.Version.By.DisplayName),
		})
	}
	return out, false, nil
}

func (s *Service) page(ctx context.Context, c *connection, q Query, pos cursor) (Result, error) {
	id := q.PageID
	if !idPattern.MatchString(id) {
		return Result{}, errUnavailable
	}
	format := strings.ToLower(strings.TrimSpace(q.Format))
	if format == "" {
		format = "markdown"
	}
	if format != "markdown" && format != "storage" {
		return Result{}, errors.New("invalid format: use markdown or storage")
	}
	section := strings.TrimSpace(q.Section)
	if len(section) > 256 || strings.IndexFunc(section, unicode.IsControl) >= 0 {
		return Result{}, errors.New("invalid section filter")
	}
	if section != "" && format != "markdown" {
		return Result{}, errors.New("section filter requires markdown format")
	}

	var p content
	if c.Edition == cloud {
		if err := s.request(ctx, c, "/api/v2/pages/"+id, url.Values{"body-format": {"storage"}}, nil, &p); err != nil {
			return Result{}, err
		}
		if !idPattern.MatchString(p.SpaceID) {
			return Result{}, errMalformed
		}
		p.Type = "page"
		if err := s.request(ctx, c, "/api/v2/spaces/"+p.SpaceID, nil, nil, &p.Space); err != nil {
			return Result{}, err
		}
	} else {
		if err := s.request(ctx, c, "/rest/api/content/"+id, url.Values{"expand": {"space,version,body.storage"}}, nil, &p); err != nil {
			return Result{}, err
		}
	}
	if p.ID != id || p.Body.Storage.Value == nil || p.Version.Number <= 0 {
		return Result{}, errMalformed
	}
	item, err := p.item(c)
	if err != nil {
		return Result{}, err
	}
	storage := *p.Body.Storage.Value
	if c.containsCredential(storage) {
		return Result{}, errMalformed
	}
	if pos.Offset == 0 {
		attachments, unavailable, err := s.listConfluenceAttachments(ctx, c, id)
		if err != nil {
			return Result{}, err
		}
		item.Attachments = attachments
		item.AttachmentsUnavailable = unavailable
	}

	sectionKey := ""
	if format == "storage" {
		if pos.Offset == 0 {
			doc := renderConfluenceMarkdown(storage)
			item.Headings, item.HeadingsTotal, item.HeadingsTruncated = capHeadings(doc.headings)
		}
		item.Body = storage
	} else {
		doc := renderConfluenceMarkdown(storage)
		if pos.Offset == 0 {
			item.Headings, item.HeadingsTotal, item.HeadingsTruncated = capHeadings(doc.headings)
		}
		switch {
		case section != "":
			if !doc.ok {
				return Result{}, errors.New("cannot filter section: Confluence page storage could not be rendered as Markdown")
			}
			secBody, key, err := doc.extractSection(section)
			if err != nil {
				return Result{}, err
			}
			item.Body = secBody
			sectionKey = key
		case doc.ok:
			item.Body = doc.markdown
		default:
			item.Body = storage
		}
	}
	return c.document(item, pos, q.maxChunk, chunkScope{
		operation:  ConfluencePage,
		format:     format,
		sectionKey: sectionKey,
	})
}
