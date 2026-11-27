package core

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"

	"github.com/containers/image/v5/manifest"
	"github.com/opencontainers/go-digest"
	imgspecv1 "github.com/opencontainers/image-spec/specs-go/v1"
)

// patchDigestSize rewrites the json object holding the old digest and size with
// the new values, keeping a manifest in sync when the content digest of a blob
// or a member manifest changed after a squashfs digest fix.
func patchDigestSize(m []byte, oldDigest, newDigest string, oldSize, newSize int64) []byte {
	start := bytes.Index(m, []byte(oldDigest))
	if start < 0 {
		return m
	}
	begIdx := bytes.LastIndex(m[0:start], []byte{'{'})
	endIdx := bytes.Index(m[start:], []byte{'}'})
	if begIdx < 0 || endIdx < 0 {
		return m
	}
	oldBytes := m[begIdx : start+endIdx]
	newBytes := bytes.ReplaceAll(oldBytes, []byte(oldDigest), []byte(newDigest))
	// replace the size on its key boundary so it can not hit a longer number
	// with the same digit prefix
	re := regexp.MustCompile(`("size"\s*:\s*)` + regexp.QuoteMeta(strconv.FormatInt(oldSize, 10)) + `(\s*[,}])`)
	newBytes = re.ReplaceAll(newBytes, []byte(fmt.Sprintf("${1}%v${2}", newSize)))
	return bytes.ReplaceAll(m, oldBytes, newBytes)
}

// manifestListDigests returns the digests of the member manifests if m is a
// docker manifest list or an OCI image index(a multi-arch image), otherwise ok is false.
func manifestListDigests(m []byte) (digests []digest.Digest, ok bool) {
	var probe struct {
		Manifests []struct {
			Digest digest.Digest `json:"digest"`
		} `json:"manifests"`
	}
	if err := json.Unmarshal(m, &probe); err != nil || probe.Manifests == nil {
		return nil, false
	}
	for _, d := range probe.Manifests {
		digests = append(digests, d.Digest)
	}
	return digests, true
}

// manifestListMembers flattens a manifest list into its platform manifests,
// resolving nested lists. lookup returns the manifest bytes of a member by its
// digest, or nil if unknown.
func manifestListMembers(m []byte, lookup func(digest string) []byte) ([][]byte, error) {
	digests, isList := manifestListDigests(m)
	if !isList {
		return [][]byte{m}, nil
	}
	var members [][]byte
	for _, d := range digests {
		sub := lookup(d.String())
		if sub == nil {
			return nil, fmt.Errorf(I18n.Sprintf("Sub manifest %s missing, please download the image again", d.String()))
		}
		deep, err := manifestListMembers(sub, lookup)
		if err != nil {
			return nil, err
		}
		members = append(members, deep...)
	}
	return members, nil
}

// ManifestHandler expends the ability of handling manifest list in schema2, but it's not finished yet
// return the digest array of manifests in the manifest list if exist.
func ManifestHandler(m []byte, t string, i *ImageSource) ([]manifest.Manifest, error) {

	var manifestInfoSlice []manifest.Manifest

	if t == manifest.DockerV2Schema2MediaType || t == imgspecv1.MediaTypeImageManifest {
		var manifestInfo manifest.Manifest
		var err error
		if t == imgspecv1.MediaTypeImageManifest {
			manifestInfo, err = manifest.OCI1FromManifest(m)
		} else {
			manifestInfo, err = manifest.Schema2FromManifest(m)
		}
		if err != nil {
			return nil, err
		}
		manifestInfoSlice = append(manifestInfoSlice, manifestInfo)
		return manifestInfoSlice, nil
	} else if t == manifest.DockerV2Schema1MediaType || t == manifest.DockerV2Schema1SignedMediaType {
		manifestInfo, err := manifest.Schema1FromManifest(m)
		if err != nil {
			return nil, err
		}
		manifestInfoSlice = append(manifestInfoSlice, manifestInfo)
		return manifestInfoSlice, nil
	} else if t == manifest.DockerV2ListMediaType || t == imgspecv1.MediaTypeImageIndex {
		var digests []imgspecv1.Descriptor
		if t == imgspecv1.MediaTypeImageIndex {
			indexInfo, err := manifest.OCI1IndexFromManifest(m)
			if err != nil {
				return nil, err
			}
			digests = indexInfo.Manifests
		} else {
			listInfo, err := manifest.Schema2ListFromManifest(m)
			if err != nil {
				return nil, err
			}
			for _, elem := range listInfo.Manifests {
				digests = append(digests, imgspecv1.Descriptor{Digest: elem.Digest})
			}
		}

		for _, desc := range digests {
			manifestByte, manifestType, err := i.source.GetManifest(i.ctx, &desc.Digest)
			if err != nil {
				return nil, err
			}
			if i.subManifests == nil {
				i.subManifests = make(map[string][]byte)
			}
			i.subManifests[desc.Digest.String()] = manifestByte

			platformSpecManifest, err := ManifestHandler(manifestByte, manifestType, i)
			if err != nil {
				return nil, err
			}

			manifestInfoSlice = append(manifestInfoSlice, platformSpecManifest...)
		}
		return manifestInfoSlice, nil
	}

	return nil, fmt.Errorf("unsupported manifest type: %v", t)
}
