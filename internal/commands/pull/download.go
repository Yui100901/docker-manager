package pull

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"docker-manager/internal/textfmt"

	shared "github.com/Yui100901/docker-manager/sdk/images"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"golang.org/x/sync/errgroup"
)

const (
	maxLayerTarBytes int64 = 512 << 30
)

func (r *PullRunner) downloadLayers(ctx context.Context, info *ImageInfo, manifest *ocispec.Manifest, auth *pullRegistryAuth, opts PullOptions, tempDir string) error {
	if err := validateManifestLayers(manifest, opts.Limits); err != nil {
		return err
	}
	if opts.resourceBudget == nil {
		initialBytes, err := workspaceRegularBytes(ctx, tempDir)
		if err != nil {
			return err
		}
		budget, err := newPullResourceBudget(opts.Limits, initialBytes)
		if err != nil {
			return err
		}
		opts.resourceBudget = budget
	}
	layers := uniqueLayerDescriptors(manifest.Layers)
	err := downloadLayersWithFunc(ctx, layers, func(workerCtx context.Context, layer ocispec.Descriptor) error {
		return r.downloadLayer(workerCtx, info, layer, auth, opts, tempDir)
	})
	if err != nil {
		return fmt.Errorf("层下载失败: %w", err)
	}
	return nil
}

func downloadLayersWithFunc(ctx context.Context, layers []ocispec.Descriptor, download func(context.Context, ocispec.Descriptor) error) error {
	g, ctx := errgroup.WithContext(ctx)
	sem := make(chan struct{}, maxLayerConcurrency)
	var scheduleErr error

schedule:
	for _, layer := range layers {
		l := layer

		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			scheduleErr = ctx.Err()
			break schedule
		}
		g.Go(func() error {
			defer func() { <-sem }()
			return download(ctx, l)
		})
	}

	if err := g.Wait(); err != nil {
		return err
	}
	return scheduleErr
}

func uniqueLayerDescriptors(layers []ocispec.Descriptor) []ocispec.Descriptor {
	seen := make(map[string]struct{}, len(layers))
	result := make([]ocispec.Descriptor, 0, len(layers))
	for _, layer := range layers {
		key := layer.Digest.String()
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		result = append(result, layer)
	}
	return result
}

func (r *PullRunner) downloadConfig(ctx context.Context, info *ImageInfo, manifest *ocispec.Manifest, auth *pullRegistryAuth, opts PullOptions, tempDir string) error {
	limits := effectivePullResourceLimits(opts.Limits)
	configFileName, err := configBlobFileNameWithLimit(manifest.Config, limits.ConfigBytes)
	if err != nil {
		return err
	}

	configURL := registryAPIURL(opts, info, "blobs", manifest.Config.Digest.String())
	data, _, err := r.fetchRegistryBytesWithRetryLimit(ctx, configURL, nil, nil, info, opts, auth, boundedReadLimit(manifest.Config.Size, limits.ConfigBytes))
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := verifyDescriptorBytes(data, manifest.Config, "镜像 config"); err != nil {
		return err
	}
	return writeFileWithinRoot(tempDir, configFileName, data, 0644)
}

func (r *PullRunner) downloadLayer(ctx context.Context, info *ImageInfo, layer ocispec.Descriptor, auth *pullRegistryAuth, opts PullOptions, tempDir string) error {
	limits := effectivePullResourceLimits(opts.Limits)
	if err := validateLayerDescriptor(layer, limits); err != nil {
		return err
	}
	budget := opts.resourceBudget
	if budget == nil {
		var err error
		budget, err = newPullResourceBudget(limits, 0)
		if err != nil {
			return err
		}
	}
	if err := budget.reserve(0, layer.Size); err != nil {
		return err
	}
	compressedReserved := true
	var expandedReserved int64
	success := false
	layerURL := registryAPIURL(opts, info, "blobs", string(layer.Digest))
	layerID := sha256Hash(string(layer.Digest))
	layerDir := filepath.Join(tempDir, layerID)
	defer func() {
		if success {
			return
		}
		_ = os.RemoveAll(layerDir)
		if expandedReserved > 0 {
			budget.release(expandedReserved, expandedReserved)
		}
		if compressedReserved {
			budget.release(0, layer.Size)
		}
	}()
	if err := os.MkdirAll(layerDir, 0755); err != nil {
		return fmt.Errorf("创建层目录失败: %w", err)
	}

	blobPath := filepath.Join(layerDir, "layer.blob")
	tarPath := filepath.Join(layerDir, "layer.tar")

	blob, err := os.OpenFile(blobPath, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	open := func(ctx context.Context, offset int64) (*http.Response, error) {
		request := func() (*http.Response, error) {
			req, err := buildGETRequest(ctx, layerURL, authHeaders(nil, auth), nil)
			if err != nil {
				return nil, err
			}
			req.Header.Set("Accept-Encoding", "identity")
			if offset > 0 {
				req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
			}
			return r.httpClient.Client.Do(req)
		}
		resp, err := request()
		if err != nil {
			return nil, err
		}
		if resp.StatusCode == http.StatusUnauthorized {
			origin, err := url.Parse(layerURL)
			if err != nil || resp.Request == nil || !sameOriginURL(origin, resp.Request.URL) {
				return resp, nil
			}
			challenge := resp.Header.Get("WWW-Authenticate")
			resp.Body.Close()
			auth, err = r.resolveRegistryAuth(ctx, challenge, info, opts)
			if err != nil {
				return nil, err
			}
			resp, err = request()
			if err != nil {
				return nil, err
			}
		}
		if opts.ProgressOutput != nil {
			resp.Body = struct {
				io.Reader
				io.Closer
			}{newDownloadProgressReader(resp.Body, opts.ProgressOutput, downloadProgressLabel(layerURL, blobPath), resp.ContentLength), resp.Body}
		}
		return resp, nil
	}
	loadErr := shared.DownloadBlob(ctx, layer, blob, open, nil)
	if err = errors.Join(loadErr, blob.Close()); err != nil {
		return fmt.Errorf("下载层失败: %w", err)
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	materialized, err := materializeLayerTarWithBudget(ctx, blobPath, tarPath, layer.MediaType, limits.ExpandedLayerBytes, budget)
	if err != nil {
		return err
	}
	expandedReserved = materialized.expandedBytes
	if !materialized.reusedBlob {
		budget.release(0, layer.Size)
	}
	compressedReserved = false
	success = true

	return nil
}

func materializeLayerTar(blobPath, tarPath, mediaType string) error {
	return materializeLayerTarWithContext(context.Background(), blobPath, tarPath, mediaType, maxLayerTarBytes)
}

func materializeLayerTarWithContext(ctx context.Context, blobPath, tarPath, mediaType string, expandedLimit int64) error {
	_, err := materializeLayerTarWithBudget(ctx, blobPath, tarPath, mediaType, expandedLimit, nil)
	return err
}

type materializedLayer struct {
	expandedBytes int64
	reusedBlob    bool
}

func materializeLayerTarWithBudget(ctx context.Context, blobPath, tarPath, mediaType string, expandedLimit int64, budget *pullResourceBudget) (materializedLayer, error) {
	if expandedLimit <= 0 {
		return materializedLayer{}, fmt.Errorf("层展开大小上限必须大于 0")
	}
	isGzip, err := fileHasGzipHeader(blobPath)
	if err != nil {
		return materializedLayer{}, fmt.Errorf("读取层文件失败: %w", err)
	}
	isZstd, err := fileHasZstdHeader(blobPath)
	if err != nil {
		return materializedLayer{}, fmt.Errorf("读取层文件失败: %w", err)
	}
	if isGzip || isGzipLayerMediaType(mediaType) {
		written, err := decompressLayerWithBudget(ctx, blobPath, tarPath, "application/vnd.oci.image.layer.v1.tar+gzip", expandedLimit, budget)
		if err != nil {
			return materializedLayer{}, fmt.Errorf("解压失败: %w", err)
		}
		if err := os.Remove(blobPath); err != nil {
			_ = os.Remove(tarPath)
			budget.release(written, written)
			return materializedLayer{}, err
		}
		return materializedLayer{expandedBytes: written}, nil
	}
	if isZstd || isZstdLayerMediaType(mediaType) {
		written, err := decompressLayerWithBudget(ctx, blobPath, tarPath, "application/vnd.oci.image.layer.v1.tar+zstd", expandedLimit, budget)
		if err != nil {
			return materializedLayer{}, fmt.Errorf("解压失败: %w", err)
		}
		if err := os.Remove(blobPath); err != nil {
			_ = os.Remove(tarPath)
			budget.release(written, written)
			return materializedLayer{}, err
		}
		return materializedLayer{expandedBytes: written}, nil
	}
	info, err := os.Lstat(blobPath)
	if err != nil {
		return materializedLayer{}, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return materializedLayer{}, fmt.Errorf("未压缩层必须是普通文件")
	}
	if info.Size() > expandedLimit {
		return materializedLayer{}, fmt.Errorf("层展开后大小 %d 超过上限 %d", info.Size(), expandedLimit)
	}
	if err := ctx.Err(); err != nil {
		return materializedLayer{}, err
	}
	if err := budget.reserve(info.Size(), 0); err != nil {
		return materializedLayer{}, err
	}
	keepReservation := false
	defer func() {
		if !keepReservation {
			budget.release(info.Size(), 0)
		}
	}()
	_ = os.Remove(tarPath)
	if err := os.Rename(blobPath, tarPath); err != nil {
		return materializedLayer{}, fmt.Errorf("保存未压缩层失败: %w", err)
	}
	keepReservation = true
	return materializedLayer{expandedBytes: info.Size(), reusedBlob: true}, nil
}

func fileHasGzipHeader(path string) (bool, error) {
	file, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer func() {
		if cerr := file.Close(); cerr != nil {
			log.Printf("警告: 关闭文件 %s 失败: %v", path, cerr)
		}
	}()
	var header [2]byte
	n, err := io.ReadFull(file, header[:])
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return false, err
	}
	return n == 2 && header[0] == 0x1f && header[1] == 0x8b, nil
}

func fileHasZstdHeader(path string) (bool, error) {
	file, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer func() {
		if cerr := file.Close(); cerr != nil {
			log.Printf("警告: 关闭文件 %s 失败: %v", path, cerr)
		}
	}()
	var header [4]byte
	n, err := io.ReadFull(file, header[:])
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return false, err
	}
	return n == 4 && header == [4]byte{0x28, 0xb5, 0x2f, 0xfd}, nil
}

func decompressLayerWithBudget(ctx context.Context, srcPath, dstPath, mediaType string, expandedLimit int64, budget *pullResourceBudget) (int64, error) {
	src, err := os.Open(srcPath)
	if err != nil {
		return 0, err
	}
	defer src.Close()
	reader, err := shared.LayerReader(src, mediaType, expandedLimit)
	if err != nil {
		return 0, err
	}
	defer reader.Close()
	return writeExpandedLayerWithBudget(ctx, dstPath, reader, expandedLimit, budget)
}

func writeExpandedLayerWithBudget(ctx context.Context, dstPath string, src io.Reader, expandedLimit int64, budget *pullResourceBudget) (written int64, resultErr error) {
	if expandedLimit <= 0 {
		return 0, fmt.Errorf("层展开大小上限必须大于 0")
	}
	partPath := dstPath + ".part"
	_ = os.Remove(partPath)
	dst, err := os.OpenFile(partPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return 0, err
	}
	var reserved int64
	defer func() {
		if resultErr != nil {
			_ = dst.Close()
			_ = os.Remove(partPath)
			budget.release(reserved, reserved)
		}
	}()
	buffer := make([]byte, 32*1024)
	for {
		if err := ctx.Err(); err != nil {
			return written, err
		}
		n, readErr := src.Read(buffer)
		if n > 0 {
			if int64(n) > expandedLimit-written {
				return written, fmt.Errorf("层展开后大小超过上限 %d", expandedLimit)
			}
			if err := budget.reserve(int64(n), int64(n)); err != nil {
				return written, err
			}
			reserved += int64(n)
			count, writeErr := dst.Write(buffer[:n])
			if writeErr != nil {
				return written, writeErr
			}
			if count != n {
				return written, io.ErrShortWrite
			}
			written += int64(n)
		}
		if readErr != nil {
			if readErr == io.EOF {
				break
			}
			return written, readErr
		}
	}
	if err := ctx.Err(); err != nil {
		return written, err
	}
	if err := dst.Sync(); err != nil {
		return written, err
	}
	if err := dst.Close(); err != nil {
		return written, err
	}
	_ = os.Remove(dstPath)
	if err := os.Rename(partPath, dstPath); err != nil {
		return written, err
	}
	return written, nil
}

func isGzipLayerMediaType(mediaType string) bool {
	return strings.HasSuffix(mediaType, "+gzip") || strings.Contains(mediaType, ".tar.gzip")
}

func isZstdLayerMediaType(mediaType string) bool {
	return strings.HasSuffix(mediaType, "+zstd") || strings.Contains(mediaType, ".tar.zstd")
}

type httpStatusError struct {
	StatusCode int
	Status     string
	Header     http.Header
}

func (e *httpStatusError) Error() string {
	return fmt.Sprintf("HTTP %d %s", e.StatusCode, e.Status)
}

type downloadProgressReader struct {
	reader     io.Reader
	output     io.Writer
	label      string
	total      int64
	downloaded int64
	started    time.Time
	lastReport time.Time
	enabled    bool
}

func newDownloadProgressReader(reader io.Reader, output io.Writer, label string, total int64) *downloadProgressReader {
	now := time.Now()
	return &downloadProgressReader{
		reader:     reader,
		output:     output,
		label:      label,
		total:      total,
		started:    now,
		lastReport: now,
		enabled:    output != nil && (total <= 0 || total >= 1024*1024),
	}
}

func (r *downloadProgressReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	if n > 0 {
		r.downloaded += int64(n)
		r.report(false)
	}
	if err == io.EOF {
		r.report(true)
	}
	return n, err
}

func (r *downloadProgressReader) report(final bool) {
	if !r.enabled {
		return
	}
	now := time.Now()
	if !final && now.Sub(r.lastReport) < downloadProgressInterval {
		return
	}
	r.lastReport = now
	elapsed := now.Sub(r.started).Seconds()
	if elapsed <= 0 {
		elapsed = 0.001
	}
	speed := float64(r.downloaded) / elapsed
	if final {
		progressPrintf(r.output, "下载完成 %s %s %s\n", r.label, textfmt.SignedBytes(r.downloaded), textfmt.Rate(speed))
		return
	}
	if r.total > 0 {
		percent := float64(r.downloaded) * 100 / float64(r.total)
		progressPrintf(r.output, "下载中 %s %s/%s %.1f%% %s\n", r.label, textfmt.SignedBytes(r.downloaded), textfmt.SignedBytes(r.total), percent, textfmt.Rate(speed))
		return
	}
	progressPrintf(r.output, "下载中 %s %s %s\n", r.label, textfmt.SignedBytes(r.downloaded), textfmt.Rate(speed))
}

func progressPrintf(w io.Writer, format string, args ...any) {
	if w == nil {
		return
	}
	pullProgressMu.Lock()
	defer pullProgressMu.Unlock()
	_, _ = fmt.Fprintf(w, format, args...)
}

func downloadProgressLabel(rawURL, outputPath string) string {
	parsed, err := url.Parse(rawURL)
	if err == nil {
		path := parsed.Path
		if idx := strings.LastIndex(path, "/blobs/"); idx >= 0 {
			digestValue := strings.TrimPrefix(path[idx+len("/blobs/"):], "sha256:")
			if digestValue != "" {
				if len(digestValue) > 12 {
					digestValue = digestValue[:12]
				}
				return "sha256:" + digestValue
			}
		}
	}
	return filepath.Base(outputPath)
}

func sleepWithContext(ctx context.Context, duration time.Duration) error {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func partialDownloadPath(outputPath string) string {
	return outputPath + ".part"
}
