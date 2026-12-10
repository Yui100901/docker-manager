package images

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	digest "github.com/opencontainers/go-digest"
	oci "github.com/opencontainers/image-spec/specs-go/v1"
)

const manifestTypes = "application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json"

var repositoryName = regexp.MustCompile(`^[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*(?:/[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*)*$`)
var registryTag = regexp.MustCompile(`^[\w][\w.-]{0,127}$`)

// Registry uses the supplied HTTP transport (CA, proxy or custom authentication).
// Authorization is scoped to BaseURL. Use an explicit http:// URL only for
// registries that the caller permits over plaintext. There is no automatic fallback.
type Registry struct {
	BaseURL       string
	HTTP          *http.Client
	Authorization string
	// Authorize may exchange a challenge for a scoped credential. It receives
	// only challenges returned by the configured registry origin.
	Authorize func(ctx context.Context, challenge string) (string, error)
}

type StatusError struct {
	Status     int
	RetryAfter string
}

func (e *StatusError) Error() string { return fmt.Sprintf("registry returned HTTP %d", e.Status) }

func (r Registry) get(ctx context.Context, repository, kind, ref string, offset int64) (*http.Response, error) {
	if !repositoryName.MatchString(repository) {
		return nil, errors.New("invalid registry repository")
	}
	if !registryTag.MatchString(ref) {
		if _, err := digest.Parse(ref); err != nil {
			return nil, errors.New("invalid registry reference")
		}
	}
	return r.request(ctx, "/v2/"+repository+"/"+kind+"/"+ref, nil, kind == "manifests", offset)
}

func (r Registry) request(ctx context.Context, path string, query url.Values, manifest bool, offset int64) (*http.Response, error) {
	u, err := url.Parse(r.BaseURL)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, errors.New("invalid registry base URL")
	}
	u.Path = path
	u.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	if r.Authorization != "" {
		req.Header.Set("Authorization", r.Authorization)
	}
	req.Header.Set("Accept-Encoding", "identity")
	if manifest {
		req.Header.Set("Accept", manifestTypes)
	}
	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}
	base := r.HTTP
	if base == nil {
		base = http.DefaultClient
	}
	httpClient := *base
	httpClient.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("too many registry redirects")
		}
		if via[len(via)-1].URL.Scheme == "https" && next.URL.Scheme != "https" {
			return errors.New("registry redirect downgraded transport")
		}
		if next.URL.User != nil {
			return errors.New("invalid registry redirect")
		}
		if next.URL.Scheme != u.Scheme || !strings.EqualFold(next.URL.Host, u.Host) {
			next.Header.Del("Authorization")
			next.Header.Del("Cookie")
			next.Header.Del("X-Registry-Auth")
			next.Header.Del("Proxy-Authorization")
		}
		if base.CheckRedirect != nil {
			return base.CheckRedirect(next, via)
		}
		return nil
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized && r.Authorize != nil && resp.Request != nil && resp.Request.URL.Scheme == u.Scheme && strings.EqualFold(resp.Request.URL.Host, u.Host) {
		challenge := resp.Header.Get("WWW-Authenticate")
		resp.Body.Close()
		header, err := r.Authorize(ctx, challenge)
		if err != nil {
			return nil, err
		}
		if header == "" {
			return nil, &StatusError{Status: http.StatusUnauthorized}
		}
		req = req.Clone(ctx)
		req.Header.Set("Authorization", header)
		resp, err = httpClient.Do(req)
		if err != nil {
			return nil, err
		}
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		resp.Body.Close()
		return nil, &StatusError{resp.StatusCode, resp.Header.Get("Retry-After")}
	}
	return resp, nil
}

func retry(ctx context.Context, attempt int, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if attempt >= 2 {
		return err
	}
	var status *StatusError
	delay := time.Duration(attempt+1) * 200 * time.Millisecond
	if errors.As(err, &status) {
		if status.Status != http.StatusTooManyRequests && status.Status < 500 {
			return err
		}
		if v := status.RetryAfter; v != "" {
			if seconds, e := strconv.ParseInt(v, 10, 32); e == nil && seconds >= 0 {
				delay = time.Duration(seconds) * time.Second
			} else if until, e := http.ParseTime(v); e == nil {
				delay = max(time.Duration(0), time.Until(until))
			}
			// Let callers reschedule long back-offs instead of holding an execution slot.
			if delay > 30*time.Second {
				return err
			}
		}
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (r Registry) metadata(ctx context.Context, repo, kind, ref string, limit int64) ([]byte, error) {
	for n := 0; ; n++ {
		resp, err := r.get(ctx, repo, kind, ref, 0)
		if err == nil {
			if resp.StatusCode != http.StatusOK || resp.ContentLength > limit {
				resp.Body.Close()
				return nil, errors.New("invalid or oversized registry metadata")
			}
			var data []byte
			data, err = io.ReadAll(io.LimitReader(resp.Body, limit+1))
			resp.Body.Close()
			if int64(len(data)) > limit {
				return nil, errors.New("registry metadata exceeds limit")
			}
			if err == nil {
				pins := []string{resp.Header.Get("Docker-Content-Digest")}
				if strings.Contains(ref, ":") {
					pins = append(pins, ref)
				}
				for _, pin := range pins {
					if pin == "" {
						continue
					}
					expected, e := digest.Parse(pin)
					if e != nil {
						return nil, e
					}
					if e = VerifyDigest(data, expected, kind); e != nil {
						return nil, e
					}
				}
				return data, nil
			}
		}
		if err = retry(ctx, n, err); err != nil {
			return nil, err
		}
	}
}

func (r Registry) resolve(ctx context.Context, repo, ref string, platform oci.Platform, limit int64) (oci.Manifest, digest.Digest, digest.Digest, error) {
	var manifest oci.Manifest
	data, err := r.metadata(ctx, repo, "manifests", ref, limit)
	if err != nil {
		return manifest, "", "", err
	}
	rootDigest := digest.FromBytes(data)
	var index oci.Index
	if err = json.Unmarshal(data, &index); err != nil {
		return manifest, "", "", err
	}
	if index.Manifests != nil {
		selected, err := SelectPlatform(&index, platform)
		if err != nil {
			return manifest, "", "", err
		}
		if err = ValidateDescriptor(*selected, "platform manifest"); err != nil {
			return manifest, "", "", err
		}
		if selected.Size > limit {
			return manifest, "", "", errors.New("platform manifest exceeds limit")
		}
		data, err = r.metadata(ctx, repo, "manifests", selected.Digest.String(), selected.Size)
		if err != nil {
			return manifest, "", "", err
		}
		if err = VerifyDescriptor(data, *selected, "platform manifest"); err != nil {
			return manifest, "", "", err
		}
	}
	if err = json.Unmarshal(data, &manifest); err != nil {
		return manifest, "", "", err
	}
	if manifest.SchemaVersion != 2 || manifest.Layers == nil {
		return manifest, "", "", errors.New("unsupported image manifest")
	}
	return manifest, digest.FromBytes(data), rootDigest, nil
}

// BlobRequest issues a GET with a requested offset. The SDK owns the returned body.
// Authentication, token challenges and transport policy remain with the supplied request.
type BlobRequest func(context.Context, int64) (*http.Response, error)

// ErrResponseTooLarge indicates the registry served more bytes than declared.
var ErrResponseTooLarge = errors.New("registry response exceeds size limit")

// DownloadBlob resumes an interrupted GET in the supplied private file. A prior
// prefix may already be present. The entire result is verified and rewound.
func DownloadBlob(ctx context.Context, d oci.Descriptor, f *os.File, open BlobRequest, progress func(Progress)) error {
	if err := ValidateDescriptor(d, "layer"); err != nil {
		return err
	}
	if f == nil || open == nil {
		return errors.New("private file and blob request required")
	}
	if d.Size > 512<<30 {
		return ErrResponseTooLarge
	}
	segments := 0
	for n := 0; ; n++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		offset, err := f.Seek(0, io.SeekEnd)
		if err != nil {
			return err
		}
		if offset > d.Size {
			return ErrResponseTooLarge
		}
		if offset == d.Size && offset > 0 {
			break
		}
		resp, err := open(ctx, offset)
		if err == nil && (resp == nil || resp.Body == nil) {
			return errors.New("registry returned an empty response")
		}
		if err == nil && resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
			err = &StatusError{resp.StatusCode, resp.Header.Get("Retry-After")}
			resp.Body.Close()
		}
		if err == nil {
			end := d.Size
			if resp.StatusCode == http.StatusPartialContent {
				var start, last, total int64
				value := resp.Header.Get("Content-Range")
				n, parseErr := fmt.Sscanf(value, "bytes %d-%d/%d", &start, &last, &total)
				if parseErr != nil || n != 3 || value != fmt.Sprintf("bytes %d-%d/%d", start, last, total) || start != offset || last < start || total != d.Size || last >= total || strings.HasPrefix(strings.ToLower(resp.Header.Get("Content-Type")), "multipart/") {
					resp.Body.Close()
					return errors.New("registry returned invalid resume range")
				}
				end = last + 1
			} else if offset != 0 {
				if err = f.Truncate(0); err == nil {
					_, err = f.Seek(0, io.SeekStart)
				}
				if err != nil {
					resp.Body.Close()
					return err
				}
				offset = 0
			}
			remaining := end - offset
			if remaining < 0 || resp.ContentLength > remaining {
				resp.Body.Close()
				return ErrResponseTooLarge
			}
			var out io.Writer = f
			if progress != nil {
				out = &progressWriter{Writer: f, completed: offset, next: offset + (1 << 20), descriptor: d, progress: progress}
			}
			wrote, e := Copy(ctx, out, io.LimitReader(resp.Body, remaining+1))
			resp.Body.Close()
			if progress != nil {
				progress(Progress{"download", d.Digest, wrote + offset, d.Size})
			}
			if wrote > remaining {
				return ErrResponseTooLarge
			}
			if wrote == remaining && e == nil {
				if end == d.Size {
					break
				}
				segments++
				if segments > 8192 {
					return errors.New("too many partial registry responses")
				}
				n = -1 // A verified complete range is progress rather than a failed attempt.
				continue
			}
			if e == nil {
				e = io.ErrUnexpectedEOF
			}
			err = e
		}
		if err = retry(ctx, n, err); err != nil {
			return err
		}
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	verifier := d.Digest.Verifier()
	if _, err := Copy(ctx, verifier, f); err != nil {
		return err
	}
	if !verifier.Verified() {
		return fmt.Errorf("registry blob digest mismatch: %s", d.Digest)
	}
	_, err := f.Seek(0, io.SeekStart)
	return err
}

type progressWriter struct {
	io.Writer
	completed, next int64
	descriptor      oci.Descriptor
	progress        func(Progress)
}

func (w *progressWriter) Write(p []byte) (int, error) {
	n, err := w.Writer.Write(p)
	w.completed += int64(n)
	if w.completed >= w.next {
		w.progress(Progress{"download", w.descriptor.Digest, w.completed, w.descriptor.Size})
		w.next = w.completed + (1 << 20)
	}
	return n, err
}
