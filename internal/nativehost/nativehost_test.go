package nativehost

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAllowedOrigin(t *testing.T) {
	for _, tc := range []struct {
		origin string
		want   bool
	}{
		{"chrome-extension://" + nativeExtIDs[0] + "/", true},
		{"chrome-extension://" + nativeExtIDs[0], true},
		{"chrome-extension://unknownextid000000000000000000/", false},
		{"https://chrome-extension://" + nativeExtIDs[0] + "/", false},
		{"", false},
	} {
		if got := allowedOrigin(tc.origin); got != tc.want {
			t.Errorf("allowedOrigin(%q) = %v, want %v", tc.origin, got, tc.want)
		}
	}
}

func TestNativeHostManifestAllowsAllIDs(t *testing.T) {
	data, err := nativeHostManifest("C:/path/absorb-agent-desktop.exe")
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Name           string   `json:"name"`
		Type           string   `json:"type"`
		Path           string   `json:"path"`
		AllowedOrigins []string `json:"allowed_origins"`
	}
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	if m.Name != nativeHostName || m.Type != "stdio" || m.Path == "" {
		t.Fatalf("unexpected manifest fields: %+v", m)
	}
	if len(m.AllowedOrigins) != len(nativeExtIDs) {
		t.Fatalf("allowed_origins count = %d, want %d", len(m.AllowedOrigins), len(nativeExtIDs))
	}
	for i, id := range nativeExtIDs {
		if m.AllowedOrigins[i] != "chrome-extension://"+id+"/" {
			t.Errorf("allowed_origins[%d] = %q, want chrome-extension://%s/", i, m.AllowedOrigins[i], id)
		}
	}
}

// ===== 帧编解码：4 字节小端长度前缀 + JSON =====

// TestNMFrameRoundTrip 写入的帧经读端还原为原载荷
func TestNMFrameRoundTrip(t *testing.T) {
	msg := []byte(`{"type":"ping","n":1234567890}`)
	var buf bytes.Buffer
	if err := writeNMMessage(&buf, msg); err != nil {
		t.Fatal(err)
	}
	got, err := readNMMessage(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, msg) {
		t.Fatalf("round-trip 不一致: %q", got)
	}
}

// TestNMFrameEndianPrefix 长度前缀必须是小端（浏览器 NM 协议规定）
func TestNMFrameEndianPrefix(t *testing.T) {
	payload := []byte(`{"a":1}`)
	var buf bytes.Buffer
	_ = writeNMMessage(&buf, payload)
	hdr := make([]byte, 4)
	copy(hdr, buf.Bytes()[:4])
	if binary.LittleEndian.Uint32(hdr) != uint32(len(payload)) {
		t.Fatalf("前缀 %v 应为小端长度 %d", hdr, len(payload))
	}
}

// TestNMFrameReadRejects 非法帧：零长度、超 1MB 上限、载荷截断均报错
func TestNMFrameReadRejects(t *testing.T) {
	var hdr [4]byte
	cases := []struct {
		name string
		in   []byte
	}{
		{"零长度", func() []byte {
			binary.LittleEndian.PutUint32(hdr[:], 0)
			b, _ := io.ReadAll(bytes.NewReader(hdr[:]))
			return b
		}()},
		{"超上限", func() []byte {
			binary.LittleEndian.PutUint32(hdr[:], 1<<20+1)
			b, _ := io.ReadAll(bytes.NewReader(hdr[:]))
			return b
		}()},
		{"载荷截断", func() []byte {
			binary.LittleEndian.PutUint32(hdr[:], 16)
			return append(append([]byte{}, hdr[:]...), []byte("short")...)
		}()},
		{"无前缀", nil},
	}
	for _, tc := range cases {
		if _, err := readNMMessage(bytes.NewReader(tc.in)); err == nil {
			t.Errorf("%s: 应报错", tc.name)
		}
	}
}

// ===== runHost 主循环：分派、应答、上报序列 =====

// hostRecorder 收集上报调用并记录宿主输出帧。
type hostRecorder struct {
	out   bytes.Buffer
	calls [][2]string // [path, reason]
}

func (r *hostRecorder) report(path, reason string) bool {
	r.calls = append(r.calls, [2]string{path, reason})
	return true
}

// newHostRunner 构造注入型宿主：writeFrame 组装 stdin 输入，outputFrames
// 解析宿主已写出的全部应答帧。
func newHostRunner(t *testing.T, rec *hostRecorder, readPort func() int) (writeFrame func(msg string), outputFrames func(t *testing.T) [][]byte, run func()) {
	var in bytes.Buffer
	writeFrame = func(msg string) {
		if err := writeNMMessage(&in, []byte(msg)); err != nil {
			t.Errorf("组装输入帧失败: %v", err)
		}
	}
	outputFrames = func(t *testing.T) [][]byte {
		t.Helper()
		var frames [][]byte
		rd := bytes.NewReader(rec.out.Bytes())
		for {
			f, err := readNMMessage(rd)
			if err != nil {
				break
			}
			frames = append(frames, f)
		}
		return frames
	}
	run = func() {
		runHost(&in, &msgWriter{w: &rec.out}, rec.report, readPort, time.Hour)
	}
	return
}

// TestRunHostPingPong ping 应答 pong；任意入站消息触发 connect 重报；EOF 上报断开。
func TestRunHostPingPong(t *testing.T) {
	rec := &hostRecorder{}
	writeFrame, outputFrames, run := newHostRunner(t, rec, func() int { return 0 })
	writeFrame(`{"type":"ping"}`)
	run()

	frames := outputFrames(t)
	if len(frames) != 1 || string(frames[0]) != `{"type":"pong"}` {
		t.Fatalf("ping 应恰好应答一帧 pong, got %v", frames)
	}
	// 设计语义：首报 connect，每条入站消息重报 connect（桥按 PID 幂等去重，
	// 桌面端重启后下一条消息即恢复状态），EOF 上报 disconnect
	if len(rec.calls) != 3 {
		t.Fatalf("上报序列应为 connect + connect 重报 + disconnect, got %v", rec.calls)
	}
	if rec.calls[0][0] != "/ext/connect" || rec.calls[0][1] != "" {
		t.Errorf("首报应为 connect: %v", rec.calls[0])
	}
	if rec.calls[1][0] != "/ext/connect" {
		t.Errorf("ping 后应重报 connect: %v", rec.calls[1])
	}
	if rec.calls[2][0] != "/ext/disconnect" || rec.calls[2][1] != "eof" {
		t.Errorf("末报应为 disconnect/eof: %v", rec.calls[2])
	}
}

// TestRunHostGetPort get-port 返回注入端口的 bridge 应答
func TestRunHostGetPort(t *testing.T) {
	rec := &hostRecorder{}
	writeFrame, outputFrames, run := newHostRunner(t, rec, func() int { return 8097 })
	writeFrame(`{"type":"get-port"}`)
	run()

	frames := outputFrames(t)
	if len(frames) != 1 {
		t.Fatalf("应恰好应答一帧, got %v", frames)
	}
	var m map[string]any
	if err := json.Unmarshal(frames[0], &m); err != nil {
		t.Fatal(err)
	}
	if m["type"] != "bridge" || m["port"].(float64) != 8097 {
		t.Fatalf("应答应为 bridge/8097, got %v", m)
	}
}

// TestRunHostIgnoresBadInput 非法 JSON 与未知类型不应答、循环继续，后续 ping 正常
func TestRunHostIgnoresBadInput(t *testing.T) {
	rec := &hostRecorder{}
	writeFrame, outputFrames, run := newHostRunner(t, rec, func() int { return 0 })
	writeFrame(`{bad json`)
	writeFrame(`{"type":"probe-ack","ok":true}`)
	writeFrame(`{"type":"ping"}`)
	run()

	frames := outputFrames(t)
	if len(frames) != 1 || string(frames[0]) != `{"type":"pong"}` {
		t.Fatalf("坏输入应被跳过, 仅 ping 得到应答, got %v", frames)
	}
}

// TestRunHostBadFrameExits 损坏帧（零长度前缀）终止宿主并上报断开
func TestRunHostBadFrameExits(t *testing.T) {
	rec := &hostRecorder{}
	var in bytes.Buffer
	in.Write([]byte{0, 0, 0, 0}) // 零长度前缀 = 非法帧
	runHost(&in, &msgWriter{w: &rec.out}, rec.report, func() int { return 0 }, time.Hour)
	last := rec.calls[len(rec.calls)-1]
	if last[0] != "/ext/disconnect" || last[1] != "eof" {
		t.Fatalf("损坏帧应上报 disconnect/eof, got %v", rec.calls)
	}
}

// ===== 端口探测与应答 =====

// TestWatchBridgePort 端口文件值变化时向浏览器侧发 probe，无变化零流量
func TestWatchBridgePort(t *testing.T) {
	rec := &hostRecorder{}
	port := 1000
	mw := &msgWriter{w: &rec.out}
	done := make(chan struct{})
	go watchBridgePort(mw, func() int { return port }, done, 5*time.Millisecond)
	time.Sleep(30 * time.Millisecond) // 稳定期：无变化不写帧
	if rec.out.Len() != 0 {
		t.Fatalf("无变化不应写帧, got %q", rec.out.String())
	}
	port = 2000
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !strings.Contains(rec.out.String(), "probe") {
		time.Sleep(5 * time.Millisecond)
	}
	close(done)
	if !strings.Contains(rec.out.String(), `{"type":"probe"}`) {
		t.Fatal("端口漂移应发出 probe")
	}
}

// TestBridgePortReply 非法端口（0）回退为 bridge/0；token 原样带回
func TestBridgePortReply(t *testing.T) {
	var m map[string]any
	if err := json.Unmarshal(bridgePortReply(8097, "tok"), &m); err != nil || m["port"].(float64) != 8097 || m["token"] != "tok" {
		t.Fatalf("合法端口应原样回显: %v %v", m, err)
	}
	if err := json.Unmarshal(bridgePortReply(0, ""), &m); err != nil || m["port"].(float64) != 0 {
		t.Fatalf("未知端口应为 0: %v %v", m, err)
	}
}

// ===== 端口文件读取与桥上报（经 APPDATA 重定向到临时目录） =====

// setupDataRoot 把 %AppData% 指到临时目录，返回其中的 bridge.port 路径。
func setupDataRoot(t *testing.T) string {
	t.Helper()
	t.Setenv("AppData", t.TempDir())
	root, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(root, "absorb-agent", "bridge.port")
}

// TestReadBridgePort 文件缺失/非法内容/合法值三分支
func TestReadBridgePort(t *testing.T) {
	portFile := setupDataRoot(t)
	if got := readBridgePort(); got != 0 {
		t.Fatalf("文件缺失应返回 0, got %d", got)
	}
	if err := os.WriteFile(portFile, []byte("not-a-port\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := readBridgePort(); got != 0 {
		t.Fatalf("非法内容应返回 0, got %d", got)
	}
	if err := os.WriteFile(portFile, []byte(" 8097 \n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := readBridgePort(); got != 8097 {
		t.Fatalf("应解析出 8097, got %d", got)
	}
	if err := os.WriteFile(portFile, []byte("70000"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := readBridgePort(); got != 0 {
		t.Fatalf("越界端口应返回 0, got %d", got)
	}
}

// TestReportExtEvent 上报到达桥端点的路径与载荷（pid 必带，reason 非空才带）；
// 端口未知时静默放弃。
func TestReportExtEvent(t *testing.T) {
	portFile := setupDataRoot(t)
	if reportExtEvent("/ext/connect", "") {
		t.Fatal("端口未知应返回 false")
	}

	var gotPath string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &gotBody)
	}))
	defer srv.Close()
	port := srv.URL[strings.LastIndex(srv.URL, ":")+1:]
	if err := os.WriteFile(portFile, []byte(port), 0o644); err != nil {
		t.Fatal(err)
	}

	if !reportExtEvent("/ext/connect", "") {
		t.Fatal("端口有效应上报成功")
	}
	if gotPath != "/ext/connect" {
		t.Fatalf("路径不符: %s", gotPath)
	}
	if pid, ok := gotBody["pid"].(float64); !ok || int(pid) != os.Getpid() {
		t.Fatalf("载荷应带宿主 PID: %v", gotBody)
	}
	if _, ok := gotBody["reason"]; ok {
		t.Fatalf("connect 事件不应带 reason: %v", gotBody)
	}

	gotBody = nil
	if !reportExtEvent("/ext/disconnect", "selfkill") {
		t.Fatal("断开上报应成功")
	}
	if gotBody["reason"] != "selfkill" {
		t.Fatalf("断开事件应带 reason: %v", gotBody)
	}
}
