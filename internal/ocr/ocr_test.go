package ocr

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func buildTestZip(t *testing.T, files map[string][]byte) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	data := buf.Bytes()
	sum := sha256.Sum256(data)
	return data, hex.EncodeToString(sum[:])
}

func TestManifestValidateAndPick(t *testing.T) {
	validSHA := strings.Repeat("a", 64)
	m := Manifest{
		Component: "rapidocr",
		Version:   "v0.2.0-ppocrv4-1",
		Artifacts: []Artifact{{
			OS:     "windows",
			Arch:   "x64",
			Name:   "rapidocr-v0.2.0-win-x64.zip",
			URLs:   []string{"https://github.com/leijiadada/absorb/releases/download/ocr-v0.2.0/rapidocr-v0.2.0-win-x64.zip"},
			SHA256: validSHA,
			Entry:  "RapidOCR-json.exe",
		}},
	}
	if err := m.Validate(); err != nil {
		t.Fatalf("Validate failed: %v", err)
	}
	art, err := m.PickArtifact("windows", "amd64")
	if err != nil || art.Name != "rapidocr-v0.2.0-win-x64.zip" {
		t.Fatalf("PickArtifact = (%+v, %v)", art, err)
	}
	if _, err := m.PickArtifact("darwin", "arm64"); !errors.Is(err, ErrNoArtifact) {
		t.Fatalf("want ErrNoArtifact, got %v", err)
	}

	// 非 HTTPS URL 必须被拒绝
	bad := m
	bad.Artifacts = []Artifact{m.Artifacts[0]}
	bad.Artifacts[0].URLs = []string{"http://example.com/a.zip"}
	if err := bad.Validate(); !errors.Is(err, ErrInsecureURL) {
		t.Fatalf("want ErrInsecureURL, got %v", err)
	}

	// 入口路径穿越必须被拒绝
	badEntry := m
	badEntry.Artifacts = []Artifact{m.Artifacts[0]}
	badEntry.Artifacts[0].Entry = "../evil.exe"
	if err := badEntry.Validate(); !errors.Is(err, ErrBadManifest) {
		t.Fatalf("want ErrBadManifest for traversal entry, got %v", err)
	}
}

func TestManagerDownloadInfo(t *testing.T) {
	for _, tc := range []struct {
		name     string
		platform string
		size     int64
		status   int
		wantErr  bool
	}{
		{"windows", "windows", 77870900, http.StatusOK, false},
		{"size omitted", "windows", 0, http.StatusOK, false},
		{"unsupported platform", "darwin", 77870900, http.StatusOK, true},
		{"manifest unavailable", "windows", 0, http.StatusNotFound, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/ocr.json" {
					t.Errorf("unexpected artifact download: %s", r.URL.Path)
				}
				w.WriteHeader(tc.status)
				_ = json.NewEncoder(w).Encode(Manifest{
					Component: ComponentName, Version: "v0.2.0",
					Artifacts: []Artifact{
						{OS: "linux", Arch: "amd64", Name: "linux.zip", URLs: []string{"https://example.com/linux.zip"}, SHA256: strings.Repeat("a", 64), Size: 123, Entry: "rapidocr"},
						{OS: "windows", Arch: "amd64", Name: "windows.zip", URLs: []string{"https://example.com/windows.zip"}, SHA256: strings.Repeat("b", 64), Size: tc.size, Entry: "RapidOCR-json.exe"},
					},
				})
			}))
			defer srv.Close()
			m := NewManager(WithManifestURL(srv.URL+"/ocr.json"), WithAllowInsecureHTTP(true), WithPlatform(tc.platform, "amd64"))
			info, err := m.DownloadInfo(context.Background())
			if (err != nil) != tc.wantErr {
				t.Fatalf("DownloadInfo error = %v", err)
			}
			if !tc.wantErr && (info.Version != "v0.2.0" || info.SizeBytes != tc.size) {
				t.Fatalf("DownloadInfo = %+v, want size %d", info, tc.size)
			}
		})
	}
}

func TestManagerOnlineInstallAndUninstall(t *testing.T) {
	t.Setenv("ABSORB_RAPIDOCR_BIN", "")
	zipBytes, zipSHA := buildTestZip(t, map[string][]byte{
		"rapidocr-v0.2.0/RapidOCR-json.exe":     []byte("fake-exe-binary"),
		"rapidocr-v0.2.0/models/det.onnx":       []byte("fake-det-model"),
		"rapidocr-v0.2.0/models/ppocr_keys.txt": []byte("中\n文\n"),
	})

	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ocr.json":
			_ = json.NewEncoder(w).Encode(Manifest{
				Component: "rapidocr",
				Version:   "v0.2.0-ppocrv4-1",
				Artifacts: []Artifact{{
					OS:     "windows",
					Arch:   "amd64",
					Name:   "rapidocr-v0.2.0-win-x64.zip",
					URLs:   []string{srvURL + "/404.zip", srvURL + "/rapidocr.zip"}, // 验证多源回退
					SHA256: zipSHA,
					Size:   int64(len(zipBytes)),
					Entry:  "RapidOCR-json.exe",
				}},
			})
		case "/rapidocr.zip":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(zipBytes)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	installDir := filepath.Join(t.TempDir(), "rapidocr")
	mgr := NewManager(
		WithInstallDir(installDir),
		WithManifestURL(srvURL+"/ocr.json"),
		WithHTTPClient(srv.Client()),
		WithPlatform("windows", "amd64"),
		WithAllowInsecureHTTP(true),
	)

	if st := mgr.Status(); st.Installed || st.State != StateNotInstalled {
		t.Fatalf("initial status = %+v, want not_installed", st)
	}

	st, err := mgr.Install(context.Background())
	if err != nil {
		t.Fatalf("Install failed: %v", err)
	}
	if !st.Installed || st.State != StateInstalled || st.Source != SourceManaged || st.Version != "v0.2.0-ppocrv4-1" {
		t.Fatalf("installed status = %+v", st)
	}
	if !strings.HasSuffix(filepath.ToSlash(st.BinPath), "rapidocr-v0.2.0/RapidOCR-json.exe") {
		t.Fatalf("unexpected binPath: %s", st.BinPath)
	}
	if st.DiskBytes <= 0 {
		t.Fatalf("expected positive diskBytes, got %d", st.DiskBytes)
	}

	// 卸载后恢复 not_installed
	st, err = mgr.Uninstall()
	if err != nil {
		t.Fatalf("Uninstall failed: %v", err)
	}
	if st.Installed || st.State != StateNotInstalled {
		t.Fatalf("after uninstall status = %+v", st)
	}
}

func TestManagerChecksumMismatch(t *testing.T) {
	t.Setenv("ABSORB_RAPIDOCR_BIN", "")
	zipBytes, _ := buildTestZip(t, map[string][]byte{
		"RapidOCR-json.exe": []byte("tampered"),
	})
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ocr.json":
			_ = json.NewEncoder(w).Encode(Manifest{
				Component: "rapidocr",
				Version:   "v0.2.0",
				Artifacts: []Artifact{{
					OS:     "windows",
					Arch:   "amd64",
					Name:   "rapidocr.zip",
					URLs:   []string{srvURL + "/rapidocr.zip"},
					SHA256: strings.Repeat("0", 64), // 故意错误校验和
					Entry:  "RapidOCR-json.exe",
				}},
			})
		case "/rapidocr.zip":
			_, _ = w.Write(zipBytes)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	mgr := NewManager(
		WithInstallDir(filepath.Join(t.TempDir(), "rapidocr")),
		WithManifestURL(srvURL+"/ocr.json"),
		WithHTTPClient(srv.Client()),
		WithPlatform("windows", "amd64"),
		WithAllowInsecureHTTP(true),
	)
	_, err := mgr.Install(context.Background())
	if !errors.Is(err, ErrChecksum) {
		t.Fatalf("want ErrChecksum, got %v", err)
	}
	if st := mgr.Status(); st.Installed || st.State != StateError {
		t.Fatalf("status after checksum failure = %+v", st)
	}
}

func TestUnzipSafeBlocksZipSlip(t *testing.T) {
	zipBytes, _ := buildTestZip(t, map[string][]byte{
		"../../escape.txt": []byte("pwned"),
	})
	zipFile := filepath.Join(t.TempDir(), "evil.zip")
	if err := os.WriteFile(zipFile, zipBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	err := unzipSafe(context.Background(), zipFile, filepath.Join(t.TempDir(), "out"))
	if !errors.Is(err, ErrZipUnsafe) {
		t.Fatalf("want ErrZipUnsafe, got %v", err)
	}
}

func TestOfflineZipImportAndHTTPAPI(t *testing.T) {
	t.Setenv("ABSORB_RAPIDOCR_BIN", "")
	zipBytes, zipSHA := buildTestZip(t, map[string][]byte{
		"RapidOCR-json.exe": []byte("offline-exe"),
	})
	zipFile := filepath.Join(t.TempDir(), "offline.zip")
	if err := os.WriteFile(zipFile, zipBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(
		WithInstallDir(filepath.Join(t.TempDir(), "rapidocr")),
		WithPlatform("windows", "amd64"),
	)
	mux := http.NewServeMux()
	NewAPI(mgr).Register(mux)

	// 1. GET /api/ocr/status -> not_installed
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/ocr/status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status GET code = %d", rec.Code)
	}

	// 2. POST /api/ocr/install (offline zip + sha256)
	body, _ := json.Marshal(map[string]string{
		"offlineZipPath": zipFile,
		"sha256":         zipSHA,
	})
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/ocr/install", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("offline install code = %d body=%s", rec.Code, rec.Body.String())
	}
	var st Status
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil || !st.Installed || st.Source != SourceManaged {
		t.Fatalf("offline install status = %+v, err=%v", st, err)
	}

	// 3. DELETE /api/ocr -> uninstalled
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/ocr", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("uninstall code = %d", rec.Code)
	}
	st = Status{}
	_ = json.Unmarshal(rec.Body.Bytes(), &st)
	if st.Installed || st.State != StateNotInstalled {
		t.Fatalf("after DELETE status = %+v", st)
	}
}
