package main

import (
	"bufio"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestAppFlag(t *testing.T) {
	if !appFlag("-psn_0_12345") || !appFlag("") || appFlag("run") || appFlag("--help") {
		t.Fatal("only OS launch flags open the window; anything else is a CLI command")
	}
}

// The bridge goes first in <head>, before the viewer's own script reads the user agent.
func TestInjectBridge(t *testing.T) {
	page := `<!doctype html><html lang="en"><head><meta charset="utf-8"><script>const IN_APP=1</script></head><body></body></html>`
	out := string(injectBridge([]byte(page)))
	b, v := strings.Index(out, "window.whydiff"), strings.Index(out, "const IN_APP")
	if b < 0 || v < 0 || b > v || !strings.HasPrefix(out[strings.Index(out, "<head>")+6:], "<script>") {
		t.Fatalf("bridge must open the head, ahead of the viewer:\n%s", out)
	}
	if !strings.Contains(string(injectBridge([]byte("<p>no head</p>"))), "window.whydiff") {
		t.Fatal("a page without a head still gets the bridge")
	}
}

func TestStaticPage(t *testing.T) {
	srv := httptest.NewServer(staticPage([]byte("<html><head></head><body>map</body></html>")))
	defer srv.Close()
	res, _ := http.Get(srv.URL + "/")
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != 200 || !strings.Contains(string(body), "window.whydiff") || !strings.Contains(string(body), "map") {
		t.Fatalf("static map: %d %s", res.StatusCode, body)
	}
	if res, _ := http.Get(srv.URL + "/api/ask"); res.StatusCode != 404 {
		t.Fatal("the static map has no API")
	}
}

// Through the live proxy the page gets the bridge, the API keeps its token header, and a
// streamed answer (the ask panel's NDJSON) reaches the window as it is written, not at the end.
func TestLiveProxy(t *testing.T) {
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte("<html><head><title>map</title></head><body></body></html>"))
		case "/api/ask":
			if r.Header.Get("x-whydiff-token") != "tok" || r.Method != "POST" {
				w.WriteHeader(403)
				return
			}
			w.Header().Set("Content-Type", "application/x-ndjson")
			_, _ = w.Write([]byte(`{"delta":"first"}` + "\n"))
			w.(http.Flusher).Flush()
			<-release
			_, _ = w.Write([]byte(`{"done":true}` + "\n"))
		}
	}))
	defer upstream.Close()
	target, _ := url.Parse(upstream.URL + "/")
	proxy := httptest.NewServer(liveProxy(target))
	defer proxy.Close()

	res, err := http.Get(proxy.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	page, _ := io.ReadAll(res.Body)
	if !strings.Contains(string(page), "window.whydiff") || res.ContentLength != int64(len(page)) {
		t.Fatalf("the proxied page carries the bridge with a matching length: %s", page)
	}

	req, _ := http.NewRequest("POST", proxy.URL+"/api/ask", strings.NewReader(`{"q":"why"}`))
	req.Header.Set("x-whydiff-token", "tok")
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	first := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(res.Body).ReadString('\n')
		first <- line
	}()
	select {
	case l := <-first:
		if !strings.Contains(l, "first") {
			t.Fatalf("first chunk: %q", l)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the first chunk of a streamed answer must arrive before the answer ends")
	}
	close(release)
}

// The app — with the embedded plugin and renderer — compiles as one binary, and that binary
// answers as the CLI (the packaging guard's job for the Wails build).
func TestAppBinaryIsAlsoTheCLI(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the app")
	}
	bin := t.TempDir() + "/whydiff-app"
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build ./app: %v\n%s", err, out)
	}
	out, _ := exec.Command(bin, "no-such-command").CombinedOutput()
	if !strings.Contains(string(out), "no-such-command") {
		t.Fatalf("an unknown command is answered by the CLI path, not by opening a window: %s", out)
	}
}
