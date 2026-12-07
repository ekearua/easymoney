package app

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"net/http"
	"sync"
)

// staticAssets serves the embedded static tree with a content-derived ETag.
// Without a validator the embedded file server sends no caching headers, so
// browsers re-download the brand font on every reload and briefly paint the
// fallback face before swapping to Montserrat.
func staticAssets(fsys fs.FS) http.Handler {
	files := http.FileServer(http.FS(fsys))
	var once sync.Once
	var etag string
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { etag = staticTreeETag(fsys) })
		if etag != "" {
			w.Header().Set("ETag", etag)
			w.Header().Set("Cache-Control", "public, max-age=0, must-revalidate")
		}
		files.ServeHTTP(w, r)
	})
}

// staticTreeETag hashes every embedded static file once per process. A rebuild
// changes the hash, so a revalidating browser picks up new CSS, scripts and
// fonts immediately, while an unchanged build answers 304 Not Modified.
func staticTreeETag(fsys fs.FS) string {
	h := sha256.New()
	err := fs.WalkDir(fsys, "static", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if _, err := io.WriteString(h, path+"\x00"); err != nil {
			return err
		}
		f, err := fsys.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(h, f)
		return err
	})
	if err != nil {
		return ""
	}
	return `"` + hex.EncodeToString(h.Sum(nil))[:32] + `"`
}
