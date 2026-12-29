package notes

import (
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// oneAnswer is a store that gives every request but the opening one this answer, and notes it.
func oneAnswer(t *testing.T, status int, body string) (*Store, *[]string) {
	t.Helper()
	var asked []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodOptions {
			return
		}
		sent, _ := io.ReadAll(r.Body)
		asked = append(asked, strings.TrimSpace(r.Method+" "+r.URL.Path+" "+r.Header.Get("Depth")+r.Header.Get("Content-Type")+" "+string(sent)))
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(server.Close)
	store, err := New(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	return store, &asked
}

func TestFilesBesideTheNotes(t *testing.T) {
	for name, tc := range map[string]struct {
		do    func(*Store) error
		asked string
		fine  []int
	}{
		"make a folder": {
			func(s *Store) error { return s.MakeFolder(t.Context(), "/runs/") },
			"MKCOL /runs/", []int{http.StatusCreated, http.StatusMethodNotAllowed},
		},
		"write a file": {
			func(s *Store) error {
				return s.Write(t.Context(), "/runs/a.md", strings.NewReader("text"), "text/markdown")
			},
			"PUT /runs/a.md text/markdown text", []int{http.StatusCreated, http.StatusNoContent},
		},
		"remove a folder": {
			func(s *Store) error { return s.RemoveFolder(t.Context(), "/runs/2020-01-02/") },
			"DELETE /runs/2020-01-02/", []int{http.StatusNoContent, http.StatusOK},
		},
	} {
		t.Run(name, func(t *testing.T) {
			for _, status := range tc.fine {
				store, asked := oneAnswer(t, status, "")
				if err := tc.do(store); err != nil || len(*asked) != 1 || (*asked)[0] != tc.asked {
					t.Fatalf("HTTP %d: got %v after %q, want %q", status, err, *asked, tc.asked)
				}
			}
			store, _ := oneAnswer(t, http.StatusConflict, "")
			if err := tc.do(store); err == nil {
				t.Fatal("a refusal was taken for success")
			}
		})
	}
}

func listing(entries ...string) string {
	return `<?xml version="1.0"?><D:multistatus xmlns:D="DAV:">` + strings.Join(entries, "") + `</D:multistatus>`
}

// entry is a file with this size, or a folder.
func entry(path, size string) string {
	if strings.HasSuffix(path, "/") {
		size = "<D:resourcetype><D:collection/></D:resourcetype>"
	} else if size != "" {
		size = "<D:getcontentlength>" + size + "</D:getcontentlength>"
	}
	return "<D:response><D:href>" + path + "</D:href><D:propstat><D:prop>" + size + "</D:prop></D:propstat></D:response>"
}

func TestTheSizesBelowAFolder(t *testing.T) {
	store, asked := oneAnswer(t, http.StatusMultiStatus,
		listing(entry("/runs/", ""), entry("/runs/2020-01-02/", ""), entry("/runs/2020-01-02/a%20b.md", "12")))
	sizes, err := store.Sizes(t.Context(), "/runs/")
	want := map[string]int64{"/runs/2020-01-02/": 0, "/runs/2020-01-02/a b.md": 12}
	if err != nil || !maps.Equal(sizes, want) {
		t.Fatalf("got %v and %v, want %v", sizes, err, want)
	}
	if len(*asked) != 1 || (*asked)[0] != "PROPFIND /runs/ infinity" {
		t.Fatalf("asked %q", *asked)
	}
}

// A listing that proves nothing must not look like an empty folder.
func TestAnUnreadableListingIsAnError(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
	}{
		"refused":         {http.StatusForbidden, ""},
		"empty":           {http.StatusMultiStatus, listing()},
		"cut off":         {http.StatusMultiStatus, listing(entry("/runs/", ""))[:80]},
		"another folder":  {http.StatusMultiStatus, listing(entry("/runs/", ""), entry("/memory/a", "1"))},
		"a negative size": {http.StatusMultiStatus, listing(entry("/runs/", ""), entry("/runs/a", "-1"))},
		"no size":         {http.StatusMultiStatus, listing(entry("/runs/", ""), entry("/runs/a", ""))},
		"a worded size":   {http.StatusMultiStatus, listing(entry("/runs/", ""), entry("/runs/a", "much"))},
	} {
		t.Run(name, func(t *testing.T) {
			store, _ := oneAnswer(t, tc.status, tc.body)
			if sizes, err := store.Sizes(t.Context(), "/runs/"); err == nil {
				t.Fatalf("got %v", sizes)
			}
		})
	}
}

func TestRcloneKeepsTheFilesBesideTheNotes(t *testing.T) {
	binary := os.Getenv("RCLONE_TEST_BINARY")
	if binary == "" {
		t.Skip("the pinned rclone fixture is available only in the integration run")
	}
	store, err := New(rcloneGateway(t, binary, t.TempDir(), nil))
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	for _, folder := range []string{"/runs/", "/runs/2020-01-02/", "/runs/2020-01-02/", "/runs/rows/"} {
		if err := store.MakeFolder(ctx, folder); err != nil {
			t.Fatalf("make %s: %v", folder, err)
		}
	}
	for name, content := range map[string]string{"/runs/2020-01-02/report.md": "old", "/runs/rows/a.json": "row"} {
		for _, version := range []string{"first", content} {
			if err := store.Write(ctx, name, strings.NewReader(version), "text/plain"); err != nil {
				t.Fatalf("write %s: %v", name, err)
			}
		}
	}
	kept := map[string]int64{"/runs/rows/": 0, "/runs/rows/a.json": 3}
	all := maps.Clone(kept)
	all["/runs/2020-01-02/"], all["/runs/2020-01-02/report.md"] = 0, 3
	if sizes, err := store.Sizes(ctx, "/runs/"); err != nil || !maps.Equal(sizes, all) {
		t.Fatalf("got %v and %v, want %v", sizes, err, all)
	}
	if err := store.RemoveFolder(ctx, "/runs/2020-01-02/"); err != nil {
		t.Fatal(err)
	}
	if sizes, err := store.Sizes(ctx, "/runs/"); err != nil || !maps.Equal(sizes, kept) {
		t.Fatalf("got %v and %v after the removal, want %v", sizes, err, kept)
	}
	if _, err := store.Sizes(ctx, "/gone/"); err == nil {
		t.Fatal("a folder that is not there was listed")
	}
}
