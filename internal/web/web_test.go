package web

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"unicode"
)

// The dashboard fetches ./api/… relative to its own address so it works behind
// code-server's /proxy/<port>/. code-server serves /proxy/<port> and
// /proxy/<port>/ as the same page, and the server cannot tell the two apart;
// opened without the trailing slash every call lands on /proxy/api/… and the
// roster stays empty. The page has to move itself to the slashed address before
// its first request.
func TestIndexMovesProxiedAddressToTrailingSlash(t *testing.T) {
	const pattern = `^(.*\/proxy\/)\d+$`
	const guard = `if(/` + pattern + `/.test(location.pathname))location.replace(location.pathname+"/"+location.search+location.hash)`

	rec := httptest.NewRecorder()
	(&server{}).handleIndex(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / = %d, want 200", rec.Code)
	}
	page := rec.Body.String()

	title := strings.Index(page, "<title>agentbus</title>")
	if title < 0 {
		t.Fatal("dashboard title missing")
	}
	afterTitle := strings.TrimLeftFunc(page[title+len("<title>agentbus</title>"):], unicode.IsSpace)
	script, ok := strings.CutPrefix(afterTitle, "<script>")
	if !ok {
		t.Fatal("the first element after <title> is not the address guard")
	}
	code, _, _ := strings.Cut(script, "</script>")
	if !strings.Contains(code, guard) {
		t.Fatalf("address guard missing right after <title>:\n%s", code)
	}
	api := strings.Index(page, `"./api/"`)
	if api < 0 {
		t.Fatal("relative api path missing from the page")
	}
	if strings.Index(page, guard) > api {
		t.Fatal("an api call appears before the address guard")
	}

	// RE2 reads the pattern the same way the browser does: only a bare
	// /proxy/<port> address matches; the slashed form, a direct loopback visit
	// and deeper paths stay where they are.
	re := regexp.MustCompile(pattern)
	for _, path := range []string{"/proxy/8787", "/proxy/18787"} {
		if !re.MatchString(path) {
			t.Errorf("%s should move to its slashed address", path)
		}
	}
	for _, path := range []string{"/proxy/8787/", "/", "/proxy/8787/a2a/bob"} {
		if re.MatchString(path) {
			t.Errorf("%s must stay put", path)
		}
	}
}

func TestIndexIsServedOnlyAtRoot(t *testing.T) {
	for _, path := range []string{"/index.html", "/a2a"} {
		rec := httptest.NewRecorder()
		(&server{}).handleIndex(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", path, rec.Code)
		}
	}
}
