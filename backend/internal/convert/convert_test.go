package convert

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func makeZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError}))
}

func TestConverterSandboxAndLimits(t *testing.T) {
	if _, err := exec.LookPath("pdftotext"); err != nil {
		t.Skip("poppler-utils not installed")
	}
	c := New(discardLogger())
	sandboxed := c.sandbox() != ""
	t.Logf("bwrap sandbox in use: %v", sandboxed)
	if sandboxed {
		// Inside the sandbox the converter sees no home directory and no network.
		out, err := c.run(context.Background(), nil, "sh", "-c", "ls /home 2>&1; cat /etc/hostname 2>&1; getent hosts example.com || echo no-network")
		home := filepath.Base(os.Getenv("HOME"))
		if err != nil || (len(home) > 1 && strings.Contains(string(out), home)) || !strings.Contains(string(out), "no-network") {
			t.Fatalf("sandbox is leaky: %q %v", out, err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := c.run(ctx, nil, "sleep", "5"); err == nil {
		t.Fatal("timeout not enforced")
	}
	if _, err := c.run(context.Background(), nil, "head", "-c", strconv.Itoa(maxConverterOut+10), "/dev/zero"); err == nil {
		t.Fatal("output limit not enforced")
	}
}

func TestSniffAndDecode(t *testing.T) {
	cases := []struct {
		data           []byte
		filename, mime string
		want           string
	}{
		{[]byte("%PDF-1.4\n%%EOF\n"), "a.bin", "application/octet-stream", "pdf"},
		{[]byte("hello, world\n"), "notes", "application/octet-stream", "text"},
		{[]byte("a,b\n1,2\n"), "data.csv", "text/csv", "text"},
		{[]byte("{\"a\":1}"), "x.json", "application/json", "text"},
		{[]byte("plain words"), "x.exe", "application/x-msdownload", "other"},
		{[]byte{0, 1, 2, 3, 0, 0}, "x.txt", "text/plain", "other"},
		{append([]byte{0, 0, 0, 24}, []byte("ftypheic\x00\x00\x00\x00")...), "IMG.HEIC", "image/heic", "heic"},
		{makeZip(t, map[string]string{"ppt/presentation.xml": "x"}), "s.pptx", "", "pptx"},
		{[]byte("GIF89a......"), "a.gif", "", "gif"},
	}
	for _, c := range cases {
		if got := SniffKind(c.data, c.filename, c.mime); got != c.want {
			t.Errorf("SniffKind(%s) = %s, want %s", c.filename, got, c.want)
		}
	}
	utf16le := []byte{0xFF, 0xFE, 'H', 0, 'i', 0, 0xAC, 0x20} // "Hi€"
	if got := decodeText(utf16le); got != "Hi€" {
		t.Errorf("utf-16: %q", got)
	}
	if got := decodeText([]byte("\xEF\xBB\xBFa\r\nb")); got != "a\nb" {
		t.Errorf("bom/crlf: %q", got)
	}
	c := New(discardLogger())
	c.Disabled = true
	out, err := c.Convert(context.Background(), []byte("<html><body><h1>Menu</h1><p>Pizza &amp; salad</p></body></html>"), "menu.html", "text/html")
	if err != nil || out.Text != "Menu\nPizza & salad" {
		t.Errorf("html attachment: %q %v", out.Text, err)
	}
	// A zip bomb disguised as .docx: 65 MB of XML that compresses to almost nothing.
	var bomb bytes.Buffer
	zw := zip.NewWriter(&bomb)
	w, _ := zw.Create("word/document.xml")
	chunk := bytes.Repeat([]byte("<w:t>a</w:t>"), 1<<16)
	for n := 0; n <= maxDocxXML; n += len(chunk) {
		w.Write(chunk)
	}
	zw.Close()
	if _, err := docxText(bomb.Bytes()); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Errorf("zip bomb (%d bytes compressed): %v", bomb.Len(), err)
	}
}
