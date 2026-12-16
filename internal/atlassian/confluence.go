package atlassian

import (
	"context"
	"net/url"
	"strconv"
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

func (s *Service) page(ctx context.Context, c *connection, id string, pos cursor) (Result, error) {
	if !idPattern.MatchString(id) {
		return Result{}, errUnavailable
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
	item.Body = *p.Body.Storage.Value
	return c.document(item, pos)
}
