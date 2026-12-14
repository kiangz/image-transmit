package core

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/ioutil"
	"os"
	"path/filepath"
	"strings"
	"time"

	log "github.com/cihub/seelog"
	"github.com/containers/image/v5/types"
	"github.com/opencontainers/go-digest"
	"github.com/pkg/errors"
	"gopkg.in/yaml.v2"
)

type OfflineDownTask struct {
	ctx      *TaskContext
	url      string
	is       *ImageSource
	pathname string
	format   string // tar, docker or squashfs
}

func NewOfflineDownTask(ctx *TaskContext, url string, is *ImageSource, pathname string, format string) Task {
	return &OfflineDownTask{
		ctx:      ctx,
		url:      url,
		is:       is,
		pathname: pathname,
		format:   format,
	}
}

func (t *OfflineDownTask) Name() string {
	return t.url
}

func (t *OfflineDownTask) Callback(success bool, content string) {
}

func (t *OfflineDownTask) StatDown(size int64, duration time.Duration) {

}
func (t *OfflineDownTask) StatUp(size int64, duration time.Duration) {

}
func (t *OfflineDownTask) Status() string {
	return ""
}

// BaseName builds the output base name of the image archive: [prefix_]imagename_tag
func (t *OfflineDownTask) BaseName() string {
	repo := t.is.GetRepository()
	if i := strings.LastIndex(repo, "/"); i >= 0 {
		repo = repo[i+1:]
	}
	tag := t.is.GetTag()
	if tag == "" {
		tag = "latest"
	}
	name := repo + "_" + tag
	if _, prefix := OutPrefixSplit(); prefix != "" {
		name = prefix + "_" + name
	}
	return sanitizeFilename(name)
}

// Run downloads one image. When singlefile is on, all images are packed into
// the shared data file created by the entry program; otherwise each image is
// packed into its own data file named after the image name and tag, with a
// matching meta file beside it. Duplicate names overwrite the previous file.
// On failure the incomplete package of this image is discarded, other images
// are not affected.
func (t *OfflineDownTask) Run(tid int) error {
	srcUrl := fmt.Sprintf("%s/%s:%s", t.is.GetRegistry(), t.is.GetRepository(), t.is.GetTag())
	manifestByte, manifestType, err := t.is.GetManifest()
	if err != nil {
		return errors.New(I18n.Sprintf("Failed to get manifest from %s error: %v", srcUrl, err))
	}
	t.ctx.Info(I18n.Sprintf("Get manifest from %s", srcUrl))

	blobInfos, err := t.is.GetBlobInfos(manifestByte, manifestType)
	if err != nil {
		return errors.New(I18n.Sprintf("Get blob info from %s error: %v", srcUrl, err))
	}

	// singlefile mode: every image shares the data file and meta of the run
	single := t.ctx.SingleWriter != nil || t.ctx.SquashfsTar != nil

	var baseName string
	var datafilePath string
	var cm *CompressionMetadata
	if single {
		cm = t.ctx.CompMeta
		defer cm.ClearDoing(tid)
	} else {
		compressor := "tar"
		if t.format == "squashfs" {
			compressor = "squashfs"
		}
		cm, err = NewCompressionMetadata(compressor)
		if err != nil {
			return err
		}
		baseName = t.BaseName()
		defer lockImageFile(filepath.Join(t.pathname, baseName))()
	}

	cm.AddImage(t.url, string(manifestByte))
	// keep the member manifests of a manifest list(multi-arch image), they are
	// needed to rebuild the image on upload
	for d, sub := range t.is.SubManifests() {
		cm.AddSubManifest(t.url, d, string(sub))
	}

	var tarWriter *ImageCompressedTarWriter
	var dockerWriter *DockerSaver
	var squashfsWriter *SquashfsTar
	complete := false
	if !single {
		datafileName := baseName + ".tar"
		if t.format == "squashfs" {
			datafileName = baseName + ".squashfs"
		}
		datafilePath = filepath.Join(t.pathname, datafileName)
		t.ctx.Info(I18n.Sprintf("Create data file: %s", datafileName))

		if t.format == "squashfs" {
			if _, err := t.ctx.Temp.SavePath(baseName); err != nil {
				return err
			}
			squashfsWriter, err = NewSquashfsTar(TEMP_DIR, baseName, "")
			if err != nil {
				return err
			}
		} else if t.format == "docker" {
			dockerWriter = NewDockerSaver(t.ctx, datafilePath)
		} else {
			tarWriter, err = NewImageCompressedTarWriter(datafilePath, "tar")
			if err != nil {
				return err
			}
		}

		defer func() {
			if complete {
				return
			}
			if tarWriter != nil {
				tarWriter.Close()
			}
			if dockerWriter != nil {
				dockerWriter.tarWriter.Close()
				dockerWriter.cmdWriter.Close()
			}
			os.Remove(datafilePath)
			t.ctx.Error(I18n.Sprintf("Download incomplete, discarded package: %s", baseName))
		}()
	}

	appendBlob := func(entryName, blobName string, size int64, blob io.ReadCloser) (int64, error) {
		if single {
			if t.ctx.SquashfsTar != nil {
				if t.ctx.Cache != nil {
					matched, filename := t.ctx.Cache.Match(blobName, size)
					if !matched {
						r, w, _ := t.ctx.Cache.SaveStream(blobName, blob)
						err := t.ctx.AppendSquashfs(blobName, size, r)
						w.Close()
						if err != nil {
							return 0, errors.New(I18n.Sprintf("Save Stream file to cache failed: %v", err))
						}
						return size, nil
					}
					blob.Close()
					r, err := t.ctx.Cache.Reuse(blobName)
					t.ctx.Debug(I18n.Sprintf("Reuse cache: %s", filename))
					if err != nil {
						return 0, errors.New(I18n.Sprintf("Read file from cache failed: %v", err))
					}
					return 0, t.ctx.AppendSquashfs(blobName, size, r)
				}
				return size, t.ctx.AppendSquashfs(blobName, size, blob)
			}

			// shared tar/docker package: stage the blob into cache or temp first,
			// the writer serializes the appends into the one data file
			if t.ctx.Cache != nil {
				matched, filename := t.ctx.Cache.Match(blobName, size)
				if !matched {
					saved, err := t.ctx.Cache.SaveFile(blobName, blob, size)
					if err != nil {
						return 0, errors.New(I18n.Sprintf("Save Stream file to cache failed: %v", err))
					}
					if err := t.ctx.SingleWriter.AddFile(saved); err != nil {
						return 0, err
					}
					return size, nil
				}
				blob.Close()
				t.ctx.Debug(I18n.Sprintf("Reuse cache: %s", filename))
				return 0, t.ctx.SingleWriter.AddFile(filename)
			}
			filename, err := t.ctx.Temp.SaveFile(blobName, blob, size)
			if err != nil {
				return 0, errors.New(I18n.Sprintf("Save Stream file to temp failed: %v", err))
			}
			if err := t.ctx.SingleWriter.AddFile(filename); err != nil {
				return 0, err
			}
			return size, nil
		}

		write := func(r io.ReadCloser) error {
			if tarWriter != nil {
				return tarWriter.AppendFileStream(entryName, size, r)
			}
			if dockerWriter != nil {
				return dockerWriter.AppendFileStream(entryName, size, r)
			}
			return squashfsWriter.AppendFileStream(entryName, size, r)
		}
		if t.ctx.Cache != nil {
			matched, filename := t.ctx.Cache.Match(blobName, size)
			if !matched {
				r, w, _ := t.ctx.Cache.SaveStream(blobName, blob)
				err := write(r)
				w.Close()
				if err != nil {
					return 0, errors.New(I18n.Sprintf("Save Stream file to cache failed: %v", err))
				}
				return size, nil
			}
			blob.Close()
			r, err := t.ctx.Cache.Reuse(blobName)
			t.ctx.Debug(I18n.Sprintf("Reuse cache: %s", filename))
			if err != nil {
				return 0, errors.New(I18n.Sprintf("Read file from cache failed: %v", err))
			}
			return 0, write(r)
		}
		return size, write(blob)
	}

	var imgTotal int64
	for _, b := range blobInfos {
		imgTotal += b.Size
	}
	t.ctx.ImageProgressBegin(imgTotal)
	defer t.ctx.ImageProgressEnd(imgTotal, imgTotal)

	var dockerMetas []Manifest
	if !single && t.format == "docker" {
		// one docker-save manifest.json entry per platform manifest
		members, err := manifestListMembers(manifestByte, t.is.CachedManifest)
		if err != nil {
			return err
		}
		for _, mb := range members {
			m := Manifest{}
			json.Unmarshal(mb, &m)
			dockerMetas = append(dockerMetas, m)
		}
	}

	localDone := make(map[string]bool)
	for _, b := range blobInfos {
		begin := time.Now()
		if t.ctx.Cancel() {
			return errors.New(I18n.Sprintf("User cancelled..."))
		}

		hex := b.Digest.Hex()
		if localDone[hex] {
			t.ctx.Debug(I18n.Sprintf("Skip blob: %s", ShortenString(b.Digest.String(), 19)))
			t.ctx.ImageProgressAdd(b.Size)
			continue
		}
		if single {
			if cm.BlobExists(hex) || cm.BlobStart(hex, tid) {
				// already written into the shared package, or being written by
				// another image task
				t.ctx.Debug(I18n.Sprintf("Skip blob: %s", ShortenString(b.Digest.String(), 19)))
				t.ctx.ImageProgressAdd(b.Size)
				continue
			}
		} else if t.ctx.CompMeta.BlobExists(hex) {
			// blob covered by a history meta referenced with -inc, keep it out
			// of this package and inherit the reference into our own meta
			t.ctx.Debug(I18n.Sprintf("Skip blob: %s", ShortenString(b.Digest.String(), 19)))
			for _, ref := range t.ctx.CompMeta.BlobRefs(hex) {
				cm.BlobDone(hex, ref)
			}
			localDone[hex] = true
			t.ctx.ImageProgressAdd(b.Size)
			continue
		}

		blob, size, err := t.is.GetABlob(b)
		if err != nil {
			return errors.New(I18n.Sprintf("Get blob %s(%v) from %s failed: %v", b.Digest.String(), FormatByteSize(size), srcUrl, err))
		}
		t.ctx.Debug(I18n.Sprintf("Get a blob %s(%v) from %s success", ShortenString(b.Digest.String(), 19), FormatByteSize(size), srcUrl))

		blobName := hex + GetBlobSuffix(b)
		entryName := blobName
		if t.format == "docker" {
			if GetBlobSuffix(b) == ".json" {
				entryName = hex + ".json"
			} else {
				entryName = hex + "/layer" + GetBlobSuffix(b)
			}
		}

		netBytes, err := appendBlob(entryName, blobName, b.Size, blob)
		if err != nil {
			return err
		}
		if netBytes > 0 {
			t.ctx.StatDown(netBytes, time.Since(begin))
		}
		localDone[hex] = true
		cm.BlobDone(hex, t.url)
		t.ctx.ImageProgressAdd(b.Size)
	}

	if !single {
		if t.format == "squashfs" {
			t.ctx.Info(I18n.Sprintf("Mksquashfs Compress Start"))
			err := MakeSquashfs(t.ctx.GetLogger(), filepath.Join(TEMP_DIR, baseName), datafilePath)
			t.ctx.Info(I18n.Sprintf("Mksquashfs Compress End"))
			if err != nil {
				t.ctx.Error(I18n.Sprintf("Mksquashfs compress failed with %v", err))
				return err
			}
		} else if t.format == "docker" {
			for i := range dockerMetas {
				dockerWriter.AppendMeta(&dockerMetas[i], t.url)
			}
			dockerWriter.Close()
		} else if err := tarWriter.Close(); err != nil {
			return err
		}

		i, err := os.Stat(datafilePath)
		if err != nil {
			return t.ctx.Errorf(I18n.Sprintf("Stat data file failed: %v", err))
		}
		cm.AddDatafile(filepath.Base(datafilePath), i.Size())

		b, err := yaml.Marshal(cm)
		if err != nil {
			return t.ctx.Errorf(I18n.Sprintf("Save meta yaml file failed: %v", err))
		}
		metaFile := filepath.Join(t.pathname, baseName+"_meta.yaml")
		if err := ioutil.WriteFile(metaFile, b, os.ModePerm); err != nil {
			return t.ctx.Errorf(I18n.Sprintf("Save meta yaml file failed:%s", err))
		}
		t.ctx.Info(I18n.Sprintf("Create meta file: %s", metaFile))

		complete = true
	}
	return nil
}

type OfflineUploadTask struct {
	ctx       *TaskContext
	ids       *ImageDestination
	url       string
	path      string
	cm        *CompressionMetadata
	sfs       *SquashfsTar
	gzRetries map[*types.BlobInfo]*types.BlobInfo
}

func NewOfflineUploadTask(ctx *TaskContext, ids *ImageDestination, url string, path string, cm *CompressionMetadata, sfs *SquashfsTar) Task {
	return &OfflineUploadTask{
		ctx:       ctx,
		ids:       ids,
		url:       url,
		path:      path,
		cm:        cm,
		sfs:       sfs,
		gzRetries: make(map[*types.BlobInfo]*types.BlobInfo),
	}
}

func (t *OfflineUploadTask) Name() string {
	return t.url
}

func (t *OfflineUploadTask) Callback(bool, string) {
}

func (t *OfflineUploadTask) StatDown(size int64, duration time.Duration) {

}
func (t *OfflineUploadTask) StatUp(size int64, duration time.Duration) {

}
func (t *OfflineUploadTask) Status() string {
	return ""
}

func (t *OfflineUploadTask) Run(tid int) error {
	manifestJson := t.cm.Manifests[t.url]
	manifestByte := []byte(manifestJson)
	if len(manifestByte) == 0 {
		return fmt.Errorf(I18n.Sprintf("Manifest format error: %v, manifest: %s", "not found in meta file", t.url))
	}

	var imgTotal int64
	members, err := manifestListMembers(manifestByte, t.subManifest)
	if err != nil {
		return err
	}
	for _, mb := range members {
		m := Manifest{}
		if err := json.Unmarshal(mb, &m); err != nil {
			return fmt.Errorf(I18n.Sprintf("Manifest format error: %v, manifest: %s", err, string(mb)))
		}
		imgTotal += m.Config.Size
		for _, l := range m.Layers {
			imgTotal += l.Size
		}
	}
	t.ctx.ImageProgressBegin(imgTotal)
	defer t.ctx.ImageProgressEnd(imgTotal, imgTotal)

	var dockerSaver *DockerSaver
	if t.ctx.DockerTarget != "" {
		dockerSaver = NewDockerSaver(t.ctx, t.ctx.DockerTarget)
	}

	pushed := make(map[string]types.BlobInfo)
	if _, err := t.pushManifest(manifestByte, true, dockerSaver, pushed); err != nil {
		return err
	}
	if dockerSaver != nil {
		dockerSaver.Close()
	}
	return nil
}

// subManifest looks up a member manifest of a manifest list from the meta file
func (t *OfflineUploadTask) subManifest(d string) []byte {
	if subs := t.cm.SubManifests[t.url]; subs != nil {
		if s := subs[d]; s != "" {
			return []byte(s)
		}
	}
	return nil
}

func (t *OfflineUploadTask) dstUrl() string {
	if t.ids == nil {
		return ""
	}
	return fmt.Sprintf("%s/%s:%s", t.ids.GetRegistry(), t.ids.GetRepository(), t.ids.GetTag())
}

// pushManifest pushes one manifest of the image: for a manifest list its member
// manifests are pushed first and then the list itself. It returns the final
// manifest bytes, which may differ from the input when a squashfs digest fix
// updated a member and the reference in the parent list is patched to match.
func (t *OfflineUploadTask) pushManifest(m []byte, top bool, dockerSaver *DockerSaver, pushed map[string]types.BlobInfo) ([]byte, error) {
	digests, isList := manifestListDigests(m)
	if !isList {
		return t.pushImageManifest(m, top, dockerSaver, pushed)
	}
	for _, d := range digests {
		sub := t.subManifest(d.String())
		if sub == nil {
			return nil, fmt.Errorf(I18n.Sprintf("Sub manifest %s missing, please download the image again", d.String()))
		}
		final, err := t.pushManifest(sub, false, dockerSaver, pushed)
		if err != nil {
			return nil, err
		}
		if fd := digest.FromBytes(final); fd != d {
			m = patchDigestSize(m, d.String(), fd.String(), int64(len(sub)), int64(len(final)))
		}
	}
	if dockerSaver == nil {
		var err error
		if top {
			err = t.ids.PushManifest(m)
		} else {
			err = t.ids.PushManifestByDigest(m, digest.FromBytes(m))
		}
		if err != nil {
			return nil, fmt.Errorf(I18n.Sprintf("Put manifestList to %s error: %v", t.dstUrl(), err))
		}
		t.ctx.Info(I18n.Sprintf("Put manifestList to %s", t.dstUrl()))
	}
	return m, nil
}

// pushImageManifest pushes the blobs of one image manifest and the manifest
// itself, returning its final bytes (squashfs digest fixes are applied in place).
func (t *OfflineUploadTask) pushImageManifest(mb []byte, top bool, dockerSaver *DockerSaver, pushed map[string]types.BlobInfo) ([]byte, error) {
	m := Manifest{}
	if err := json.Unmarshal(mb, &m); err != nil {
		return nil, fmt.Errorf(I18n.Sprintf("Manifest format error: %v, manifest: %s", err, string(mb)))
	}

	var blobs []types.BlobInfo
	blobs = append(blobs, m.Config)
	blobs = append(blobs, m.Layers...)

	for i, b := range blobs {
		if t.ctx.Cancel() {
			return nil, fmt.Errorf(I18n.Sprintf("User cancelled..."))
		}
		origHex := b.Digest.Hex()
		if prev, done := pushed[origHex]; done {
			// blob handled with another manifest of this image already, a
			// fixed digest must be carried into this manifest too
			if prev.Digest != b.Digest {
				mb = patchDigestSize(mb, b.Digest.String(), prev.Digest.String(), b.Size, prev.Size)
			}
			t.ctx.ImageProgressAdd(b.Size)
			continue
		}

		blobExist := false
		var err error
		dstUrl := t.dstUrl()
		if t.ids != nil {
			blobExist, err = t.ids.CheckBlobExist(b)
			if err != nil {
				return nil, fmt.Errorf(I18n.Sprintf("Check blob %s(%v) to %s exist error: %v", b.Digest.String(), FormatByteSize(b.Size), dstUrl, err))
			}
		}
		if blobExist {
			t.ctx.Debug(I18n.Sprintf("Blob %s(%v) has been pushed to %s, will not be pulled", ShortenString(b.Digest.String(), 19), FormatByteSize(b.Size), dstUrl))
			pushed[origHex] = b
			t.ctx.ImageProgressAdd(b.Size)
			continue
		}

		var found bool = false
		for k := range t.cm.Datafiles {
			var reader io.Reader
			var netBytes int64
			if t.sfs != nil {
				rawRdr, err := t.sfs.GetFileStream(b.Digest.Hex())
				if err != nil {
					return nil, err
				}
				layerHash := sha256.New()
				rsw := NewReaderSumWrapper(rawRdr)
				io.Copy(layerHash, rsw)

				reader, err = t.sfs.GetFileStream(b.Digest.Hex())
				if err != nil {
					return nil, err
				}

				d, _ := digest.Parse("sha256:" + hex.EncodeToString(layerHash.Sum(nil)))
				if b.Digest.Hex() != d.Hex() && dockerSaver == nil { // TODO avoid some failure cases, but not know why inconsist happened
					log.Warnf("Update digest from %v to %v", b.Digest.Hex(), d.Hex())
					log.Warnf("Update digest from %v to %v", b.Size, rsw.Size)
					n := new(types.BlobInfo)
					tmpBytes, _ := json.Marshal(b)
					json.Unmarshal(tmpBytes, n)
					n.Digest = d
					n.Size = rsw.Size
					mb = patchDigestSize(mb, b.Digest.String(), n.Digest.String(), b.Size, n.Size)
					b = *n
				}
			} else {
				r, err := NewImageCompressedTarReader(filepath.Join(t.path, k), t.cm.Compressor)
				if err != nil {
					return nil, err
				}
				defer r.Close()
				rdr, name, size, eof, err := r.ReadFileStreamByName(b.Digest.Hex())
				if eof {
					continue
				}
				if err != nil {
					return nil, err
				}
				if size != b.Size {
					return nil, fmt.Errorf(I18n.Sprintf("Blob %s size mismatch, size in meta: %v, size in tar: %v", name, b.Size, size))
				}
				reader = rdr
				netBytes = size
			}

			if reader == nil {
				continue
			}

			if dockerSaver != nil {
				if i == 0 {
					dockerSaver.AppendFileStream(b.Digest.Hex()+".json", b.Size, reader)
				} else {
					dockerSaver.AppendFileStream(b.Digest.Hex()+"/layer"+GetBlobSuffix(b), b.Size, reader)
				}
				found = true
				break
			} else {
				begin := time.Now()
				err = t.ids.PutABlob(ioutil.NopCloser(reader), b)
				if err != nil {
					return nil, fmt.Errorf(I18n.Sprintf("Put blob %s(%v) to %s failed: %v", b.Digest, b.Size, t.ids.GetRegistry(), t.ids.GetRepository(), t.ids.GetTag(), err))
				} else {
					t.ctx.Debug(I18n.Sprintf("Put blob %s(%v) to %s success", ShortenString(b.Digest.String(), 19), FormatByteSize(b.Size), dstUrl))
					t.ctx.StatUp(netBytes, time.Since(begin))
					found = true
					break
				}
			}
		}
		if dockerSaver == nil && !found {
			return nil, fmt.Errorf(I18n.Sprintf("Blob not found in datafiles: %s", origHex))
		}
		pushed[origHex] = b
		t.ctx.ImageProgressAdd(b.Size)
	}

	if dockerSaver != nil {
		dockerSaver.AppendMeta(&m, t.url)
		return mb, nil
	}

	if top {
		if err := t.ids.PushManifest(mb); err != nil {
			return nil, fmt.Errorf(I18n.Sprintf("Put manifest to %s error: %v", t.dstUrl(), err))
		}
	} else {
		if err := t.ids.PushManifestByDigest(mb, digest.FromBytes(mb)); err != nil {
			return nil, fmt.Errorf(I18n.Sprintf("Put manifest to %s error: %v", t.dstUrl(), err))
		}
	}
	t.ctx.Info(I18n.Sprintf("Put manifest to %s", t.dstUrl()))
	return mb, nil
}

type Manifest struct {
	Config types.BlobInfo   `json:"config"`
	Layers []types.BlobInfo `json:"layers"`
}

type ReaderSumWrapper struct {
	reader io.Reader
	Size   int64
}

func NewReaderSumWrapper(reader io.Reader) *ReaderSumWrapper {
	return &ReaderSumWrapper{
		reader: reader,
	}
}

func (r *ReaderSumWrapper) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	r.Size = r.Size + int64(n)
	return n, err
}
