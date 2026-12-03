package netfix

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestWithPort(t *testing.T) {
	cases := map[string]string{
		"1.1.1.1":          "1.1.1.1:53",
		"8.8.8.8:5353":     "8.8.8.8:5353",
		"::1":              "[::1]:53",
		"[2001:db8::1]:53": "[2001:db8::1]:53",
		"fe80::1%wlan0":    "[fe80::1]:53",
		"not-an-ip":        "",
		"":                 "",
	}
	for in, want := range cases {
		if got := withPort(in); got != want {
			t.Errorf("withPort(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestReadNameservers(t *testing.T) {
	p := filepath.Join(t.TempDir(), "resolv.conf")
	os.WriteFile(p, []byte("# comment\nsearch lan\nnameserver 8.8.8.8\nnameserver 2001:4860:4860::8888\n"), 0o644)
	got := readNameservers(p)
	want := []string{"8.8.8.8:53", "[2001:4860:4860::8888]:53"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if readNameservers(filepath.Join(t.TempDir(), "missing")) != nil {
		t.Fatal("missing file should yield nil")
	}
}

func TestParseServerList(t *testing.T) {
	got := parseServerList(" 1.1.1.1, bogus ,9.9.9.9:53")
	want := []string{"1.1.1.1:53", "9.9.9.9:53"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}
