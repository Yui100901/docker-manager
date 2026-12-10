package images

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Page contains names and an opaque last-name cursor for the next request.
type Page struct {
	Names []string
	Next  string
}

// Catalog returns one page from the Distribution catalog endpoint.
func (r Registry) Catalog(ctx context.Context, limit int, after string) (Page, error) {
	return r.list(ctx, "/v2/_catalog", limit, after, true)
}

// Tags returns one page of tags for an exact repository.
func (r Registry) Tags(ctx context.Context, repository string, limit int, after string) (Page, error) {
	if !repositoryName.MatchString(repository) {
		return Page{}, errors.New("invalid registry repository")
	}
	return r.list(ctx, "/v2/"+repository+"/tags/list", limit, after, false)
}

func (r Registry) list(ctx context.Context, path string, limit int, after string, catalog bool) (Page, error) {
	if limit < 1 || limit > 1000 {
		return Page{}, errors.New("registry page size must be between 1 and 1000")
	}
	if len(after) > 1024 {
		return Page{}, errors.New("registry page cursor too long")
	}
	query := url.Values{"n": {strconv.Itoa(limit)}}
	if after != "" {
		query.Set("last", after)
	}
	for n := 0; ; n++ {
		resp, err := r.request(ctx, path, query, false, 0)
		if err == nil {
			if resp.StatusCode != http.StatusOK || resp.ContentLength > 4<<20 {
				resp.Body.Close()
				return Page{}, errors.New("invalid registry listing")
			}
			data, readErr := io.ReadAll(io.LimitReader(resp.Body, (4<<20)+1))
			resp.Body.Close()
			if int64(len(data)) > 4<<20 {
				return Page{}, errors.New("registry page exceeds limit")
			}
			if readErr == nil {
				var body struct{ Repositories, Tags []string }
				if err := json.Unmarshal(data, &body); err != nil {
					return Page{}, err
				}
				names := body.Tags
				if catalog {
					names = body.Repositories
				}
				if len(names) > limit {
					return Page{}, errors.New("registry returned too many results")
				}
				page := Page{Names: names}
				if link := resp.Header.Get("Link"); link != "" {
					part, _, _ := strings.Cut(link, ";")
					part = strings.TrimSpace(part)
					if len(part) < 3 || part[0] != '<' || part[len(part)-1] != '>' {
						return Page{}, errors.New("invalid registry pagination link")
					}
					// Rebuild the next request against the configured registry and endpoint.
					next, err := url.Parse(part[1 : len(part)-1])
					if err != nil {
						return Page{}, err
					}
					page.Next = next.Query().Get("last")
					if page.Next == "" || len(page.Next) > 1024 || page.Next == after {
						return Page{}, fmt.Errorf("invalid registry %s cursor", path)
					}
				}
				return page, nil
			}
			err = readErr
		}
		if err = retry(ctx, n, err); err != nil {
			return Page{}, err
		}
	}
}
