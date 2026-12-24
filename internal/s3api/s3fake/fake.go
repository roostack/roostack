// Package s3fake is an in-memory S3 bucket that keeps versions, for tests
// of s3api and what uses it: puts, deletes (a delete marker, or erasing a
// version unless the key may not), and the bucket's versioning and
// lifecycle answers. It doesn't check signatures.
package s3fake

import (
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
)

// Bucket is one bucket.
type Bucket struct {
	mu sync.Mutex
	// Name is the bucket's name (in the path).
	Name string
	// Versioning is GetBucketVersioning's status ("Enabled", or "").
	Versioning string
	// Lifecycle is GetBucketLifecycleConfiguration's answer ("" for none).
	Lifecycle string
	// NoErase refuses deleting a version (AccessDenied), as a key without
	// s3:DeleteObjectVersion; NoLifecycle refuses reading the lifecycle.
	NoErase, NoLifecycle bool
	objects              map[string][]*Version // newest first
	seq                  int
	// Calls are the requests made, "METHOD key?query".
	Calls []string
}

// Version is one version of an object, or a delete marker.
type Version struct {
	ID     string
	Marker bool
	Data   []byte
}

func (b *Bucket) add(key string, v *Version) string {
	if b.objects == nil {
		b.objects = map[string][]*Version{}
	}
	b.seq++
	v.ID = fmt.Sprintf("v%04d", b.seq)
	if b.Versioning != "Enabled" {
		b.objects[key] = nil
	}
	b.objects[key] = append([]*Version{v}, b.objects[key]...)
	return v.ID
}

// Current is an object's newest content, and false if it's hidden or
// was never there.
func (b *Bucket) Current(key string) ([]byte, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	vs := b.objects[key]
	if len(vs) == 0 || vs[0].Marker {
		return nil, false
	}
	return vs[0].Data, true
}

// Versions is how many versions (and markers) an object has.
func (b *Bucket) Versions(key string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.objects[key])
}

// ServeHTTP answers path-style requests for this bucket.
func (b *Bucket) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/")
	bucket, key, _ := strings.Cut(path, "/")
	q := r.URL.Query()
	b.Calls = append(b.Calls, r.Method+" "+key+"?"+r.URL.RawQuery)
	if bucket != b.Name {
		fail(w, http.StatusNotFound, "NoSuchBucket")
		return
	}
	switch {
	case key == "" && q.Has("versioning"):
		reply(w, struct {
			XMLName xml.Name `xml:"VersioningConfiguration"`
			Status  string   `xml:"Status,omitempty"`
		}{Status: b.Versioning})
	case key == "" && q.Has("lifecycle"):
		switch {
		case b.NoLifecycle:
			fail(w, http.StatusForbidden, "AccessDenied")
		case b.Lifecycle == "":
			fail(w, http.StatusNotFound, "NoSuchLifecycleConfiguration")
		default:
			io.WriteString(w, b.Lifecycle)
		}
	case r.Method == http.MethodPut:
		data, _ := io.ReadAll(r.Body)
		id := b.add(key, &Version{Data: data})
		if b.Versioning == "Enabled" {
			w.Header().Set("X-Amz-Version-Id", id)
		}
	case r.Method == http.MethodDelete && q.Has("versionId"):
		if b.NoErase {
			fail(w, http.StatusForbidden, "AccessDenied")
			return
		}
		vs := b.objects[key]
		i := slices.IndexFunc(vs, func(v *Version) bool { return v.ID == q.Get("versionId") })
		if i < 0 {
			fail(w, http.StatusNotFound, "NoSuchVersion")
			return
		}
		b.objects[key] = slices.Delete(vs, i, i+1)
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodDelete:
		id := b.add(key, &Version{Marker: true})
		w.Header().Set("X-Amz-Version-Id", id)
		w.WriteHeader(http.StatusNoContent)
	default:
		fail(w, http.StatusNotImplemented, "NotImplemented")
	}
}

func reply(w http.ResponseWriter, v any) {
	data, _ := xml.Marshal(v)
	w.Write(data)
}

func fail(w http.ResponseWriter, status int, code string) {
	w.WriteHeader(status)
	fmt.Fprintf(w, "<Error><Code>%s</Code><Message>%s</Message></Error>", code, code)
}
