package wpsaddon

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func TestStartServesRibbonAndInstaller(t *testing.T) {
	base := t.TempDir()
	build := filepath.Join(base, "wps-addon-build")
	if err := os.MkdirAll(build, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(build, "ribbon.xml"), []byte("<ribbon/>"), 0o644); err != nil {
		t.Fatal(err)
	}
	pub := filepath.Join(base, "wps-addon-publish")
	if err := os.MkdirAll(pub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pub, "publish.html"), []byte("install"), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Setenv(EnvAddonDir, build)
	data := t.TempDir()
	srv, err := Start(data)
	if err != nil {
		t.Fatal(err)
	}
	if srv == nil {
		t.Fatal("expected server")
	}
	defer srv.Stop()

	deadline := time.Now().Add(2 * time.Second)
	var health string
	for time.Now().Before(deadline) {
		resp, err := http.Get(srv.BaseURL() + "health")
		if err == nil {
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			health = string(b)
			if resp.StatusCode == 200 && health == "ok" {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if health != "ok" {
		t.Fatalf("health=%q", health)
	}

	resp, err := http.Get(srv.BaseURL() + "ribbon.xml")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("ribbon status %d", resp.StatusCode)
	}

	resp2, err := http.Get(srv.BaseURL() + "installer/publish.html")
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	body, _ := io.ReadAll(resp2.Body)
	if resp2.StatusCode != 200 || string(body) != "install" {
		t.Fatalf("installer status=%d body=%q", resp2.StatusCode, body)
	}

	portBytes, err := os.ReadFile(PortPath(data))
	if err != nil {
		t.Fatal(err)
	}
	n, _ := strconv.Atoi(string(portBytes))
	if n != srv.Port() {
		t.Fatalf("port file %d != %d", n, srv.Port())
	}
}

func TestStartSkipWithoutRibbon(t *testing.T) {
	t.Setenv(EnvAddonDir, t.TempDir())
	srv, err := Start(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if srv != nil {
		srv.Stop()
		t.Fatal("expected nil server when ribbon missing")
	}
}
