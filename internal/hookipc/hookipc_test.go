package hookipc_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/guilhermehto/cogitator/internal/hookipc"
)

// shortSockPath creates a short Unix-domain socket path under os.TempDir()
// to stay within macOS's 104-character sun_path limit.
func shortSockPath(t *testing.T, name string) string {
	t.Helper()
	f, err := os.CreateTemp("", name+"*.sock")
	if err != nil {
		t.Fatalf("create temp socket path: %v", err)
	}
	path := f.Name()
	f.Close()
	os.Remove(path) // remove the placeholder file; net.Listen will create the socket
	t.Cleanup(func() { os.Remove(path) })
	return path
}

// shortXDGDir creates a short directory path suitable for use as XDG_RUNTIME_DIR
// so that the resulting socket path stays within macOS's 104-char sun_path limit.
func shortXDGDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "cog-xdg")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// TestSocketPath_Consistency verifies that repeated calls return the same path
// and that the path contains the expected filename.
func TestSocketPath_Consistency(t *testing.T) {
	const filename = "cogitator-codex-hook.sock"
	first := hookipc.SocketPath(filename)
	second := hookipc.SocketPath(filename)
	if first != second {
		t.Errorf("SocketPath() not stable: %q != %q", first, second)
	}
	if !strings.HasSuffix(first, filename) {
		t.Errorf("SocketPath() = %q, want suffix %q", first, filename)
	}
}

// TestSocketPath_XDGRuntimeDir verifies that $XDG_RUNTIME_DIR is preferred
// over os.TempDir() when set.
func TestSocketPath_XDGRuntimeDir(t *testing.T) {
	dir := shortXDGDir(t)
	t.Setenv("XDG_RUNTIME_DIR", dir)

	const filename = "cogitator-codex-hook.sock"
	got := hookipc.SocketPath(filename)
	want := filepath.Join(dir, filename)
	if got != want {
		t.Errorf("SocketPath() = %q, want %q", got, want)
	}
}

// TestSocketPath_TempDirFallback verifies that os.TempDir() is used when
// $XDG_RUNTIME_DIR is unset.
func TestSocketPath_TempDirFallback(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "")

	const filename = "cogitator-codex-hook.sock"
	got := hookipc.SocketPath(filename)
	want := filepath.Join(os.TempDir(), filename)
	if got != want {
		t.Errorf("SocketPath() = %q, want %q", got, want)
	}
}

// TestFrameRoundTrip verifies that WriteFrame + ReadFrame round-trips arbitrary
// payloads without corruption.
func TestFrameRoundTrip(t *testing.T) {
	cases := [][]byte{
		[]byte(`{"hook_event_name":"SessionStart","session_id":"abc"}`),
		[]byte(`{}`),
		[]byte(strings.Repeat("x", 65536)), // large payload
		[]byte{},                           // empty payload
	}

	for _, payload := range cases {
		var buf bytes.Buffer
		if err := hookipc.WriteFrame(&buf, payload); err != nil {
			t.Fatalf("WriteFrame: %v", err)
		}
		got, err := hookipc.ReadFrame(&buf)
		if err != nil {
			t.Fatalf("ReadFrame: %v", err)
		}
		if !bytes.Equal(got, payload) {
			t.Errorf("round-trip mismatch: got %d bytes, want %d bytes", len(got), len(payload))
		}
	}
}

// TestFrameRoundTrip_ViaUnixSocket verifies that WriteFrame + ReadFrame work
// correctly over a real Unix-domain socket (not just an in-memory buffer).
func TestFrameRoundTrip_ViaUnixSocket(t *testing.T) {
	sockPath := shortSockPath(t, "cog-hook-rt")

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	defer ln.Close()

	payload := []byte(`{"hook_event_name":"PostToolUse","session_id":"test-123"}`)

	received := make(chan []byte, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		data, err := hookipc.ReadFrame(conn)
		if err != nil {
			received <- nil
			return
		}
		received <- data
	}()

	conn, err := net.Dial("unix", sockPath)
	if err != nil {
		t.Fatalf("net.Dial: %v", err)
	}
	defer conn.Close()

	if err := hookipc.WriteFrame(conn, payload); err != nil {
		t.Fatalf("WriteFrame: %v", err)
	}

	select {
	case got := <-received:
		if !bytes.Equal(got, payload) {
			t.Errorf("socket round-trip: got %q, want %q", got, payload)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for frame to be received")
	}
}

// TestSendHook_NoListener verifies that SendHook returns a non-nil error
// quickly when no listener is present — it must not hang.
func TestSendHook_NoListener(t *testing.T) {
	dir := shortXDGDir(t)
	sockPath := filepath.Join(dir, "no-listener.sock")

	start := time.Now()
	err := hookipc.SendHook(context.Background(), sockPath, strings.NewReader(`{"hook_event_name":"Stop"}`))
	elapsed := time.Since(start)

	if err == nil {
		t.Error("SendHook: expected non-nil error when no listener present, got nil")
	}
	if !errors.Is(err, hookipc.ErrListenerUnavailable) {
		t.Errorf("SendHook error = %v, want wrapping ErrListenerUnavailable", err)
	}
	// Must return well within the combined dial+write timeout (4s). Allow 3.5s
	// to avoid flakiness on slow CI while still catching hangs.
	if elapsed > 3500*time.Millisecond {
		t.Errorf("SendHook took %v, want < 3.5s (must not block caller)", elapsed)
	}
}

// TestSendHook_DeliverPayload verifies that SendHook delivers the raw stdin
// bytes as a framed message to a listening socket.
func TestSendHook_DeliverPayload(t *testing.T) {
	dir := shortXDGDir(t)
	sockPath := filepath.Join(dir, "deliver.sock")

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	defer ln.Close()

	payload := `{"hook_event_name":"UserPromptSubmit","session_id":"s1","cwd":"/tmp"}`

	received := make(chan []byte, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		data, err := hookipc.ReadFrame(conn)
		if err != nil {
			received <- nil
			return
		}
		received <- data
	}()

	if err := hookipc.SendHook(context.Background(), sockPath, strings.NewReader(payload)); err != nil {
		t.Fatalf("SendHook: %v", err)
	}

	select {
	case got := <-received:
		if string(got) != payload {
			t.Errorf("received %q, want %q", got, payload)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for payload")
	}
}

// TestReadFrame_OversizedLength verifies that ReadFrame returns a clean error
// when the length prefix exceeds maxFrameSize (1 MiB) without allocating a
// huge buffer or panicking.
func TestReadFrame_OversizedLength(t *testing.T) {
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], 0xFFFFFFFF)

	r := bytes.NewReader(hdr[:])
	_, err := hookipc.ReadFrame(r)
	if err == nil {
		t.Fatal("ReadFrame with oversized length: expected error, got nil")
	}
	if !strings.Contains(err.Error(), "frame size") && !strings.Contains(err.Error(), "maximum") {
		t.Errorf("ReadFrame oversized error = %q; want it to mention frame size or maximum", err.Error())
	}
}

// TestListen_StaleSocket verifies that Listen unlinks a stale socket file
// (no listener behind it) and successfully binds.
func TestListen_StaleSocket(t *testing.T) {
	dir := shortXDGDir(t)
	sockPath := filepath.Join(dir, "cog-stale.sock")

	// Create a stale socket file (no listener).
	f, err := os.Create(sockPath)
	if err != nil {
		t.Fatalf("create stale file: %v", err)
	}
	f.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	received := make(chan []byte, 1)
	cleanup, err := hookipc.Listen(ctx, sockPath, func(raw []byte) {
		received <- raw
	}, nil)
	if err != nil {
		t.Fatalf("Listen on stale socket: %v", err)
	}
	defer cleanup()

	conn, err := net.Dial("unix", sockPath)
	if err != nil {
		t.Fatalf("dial after stale removal: %v", err)
	}
	payload := []byte(`{"hook_event_name":"SessionStart","session_id":"s1"}`)
	if err := hookipc.WriteFrame(conn, payload); err != nil {
		conn.Close()
		t.Fatalf("WriteFrame: %v", err)
	}
	conn.Close()

	select {
	case got := <-received:
		if string(got) != string(payload) {
			t.Errorf("received %q, want %q", got, payload)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for frame after stale-socket rebind")
	}
}

// TestListen_LiveSocket verifies that Listen returns ErrListenerOwned when
// another live listener already owns the socket.
func TestListen_LiveSocket(t *testing.T) {
	dir := shortXDGDir(t)
	sockPath := filepath.Join(dir, "cog-live.sock")

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("net.Listen (first instance): %v", err)
	}
	defer ln.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	_, listenErr := hookipc.Listen(ctx, sockPath, func(_ []byte) {}, nil)
	if !errors.Is(listenErr, hookipc.ErrListenerOwned) {
		t.Errorf("Listen with live socket: got %v, want ErrListenerOwned", listenErr)
	}
}

// TestListen_CleanupUnlinks verifies that the cleanup function unlinks the
// socket file.
func TestListen_CleanupUnlinks(t *testing.T) {
	dir := shortXDGDir(t)
	sockPath := filepath.Join(dir, "cog-cleanup.sock")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cleanup, err := hookipc.Listen(ctx, sockPath, func(_ []byte) {}, nil)
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}

	if _, err := os.Stat(sockPath); err != nil {
		t.Fatalf("socket file should exist before cleanup: %v", err)
	}

	cleanup()

	if _, err := os.Stat(sockPath); !os.IsNotExist(err) {
		t.Errorf("socket file should be removed after cleanup, got: %v", err)
	}
}

// TestListen_SocketPermissions verifies that the bound Unix socket is
// accessible only by the owner (mode 0600).
func TestListen_SocketPermissions(t *testing.T) {
	dir := shortXDGDir(t)
	sockPath := filepath.Join(dir, "cog-perms.sock")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cleanup, err := hookipc.Listen(ctx, sockPath, func(_ []byte) {}, nil)
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	defer cleanup()

	info, err := os.Stat(sockPath)
	if err != nil {
		t.Fatalf("stat socket: %v", err)
	}
	perm := info.Mode().Perm()
	if perm != 0o600 {
		t.Errorf("socket permissions = %04o, want 0600", perm)
	}
}

func startEchoRPC(t *testing.T, sockPath string) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	cleanup, err := hookipc.ListenRPC(ctx, sockPath, func(req []byte) []byte {
		return append([]byte("echo:"), req...)
	}, nil)
	if err != nil {
		t.Fatalf("ListenRPC: %v", err)
	}
	t.Cleanup(cleanup)
	return cleanup
}

func TestCall_ReturnsHandlerReply(t *testing.T) {
	sockPath := filepath.Join(shortXDGDir(t), "cog-rpc.sock")
	startEchoRPC(t, sockPath)

	got, err := hookipc.Call(context.Background(), sockPath, []byte("ping"))
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	if string(got) != "echo:ping" {
		t.Errorf("reply = %q, want %q", got, "echo:ping")
	}
}

func TestCall_NoListener(t *testing.T) {
	sockPath := filepath.Join(shortXDGDir(t), "cog-rpc-none.sock")

	start := time.Now()
	_, err := hookipc.Call(context.Background(), sockPath, []byte("ping"))
	if !errors.Is(err, hookipc.ErrListenerUnavailable) {
		t.Fatalf("Call without listener: got %v, want ErrListenerUnavailable", err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Errorf("Call took %v, want within dial timeout", elapsed)
	}
}

func TestCall_SlowClientDoesNotBlockOthers(t *testing.T) {
	sockPath := filepath.Join(shortXDGDir(t), "cog-rpc-slow.sock")
	startEchoRPC(t, sockPath)

	idle, err := net.Dial("unix", sockPath)
	if err != nil {
		t.Fatalf("dial idle client: %v", err)
	}
	defer idle.Close()

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	got, err := hookipc.Call(ctx, sockPath, []byte("fast"))
	if err != nil {
		t.Fatalf("Call while another client idles: %v", err)
	}
	if string(got) != "echo:fast" {
		t.Errorf("reply = %q, want %q", got, "echo:fast")
	}
}

func TestListenRPC_StaleSocket(t *testing.T) {
	sockPath := filepath.Join(shortXDGDir(t), "cog-rpc-stale.sock")
	f, err := os.Create(sockPath)
	if err != nil {
		t.Fatalf("create stale file: %v", err)
	}
	f.Close()

	startEchoRPC(t, sockPath)

	got, err := hookipc.Call(context.Background(), sockPath, []byte("x"))
	if err != nil {
		t.Fatalf("Call after stale replacement: %v", err)
	}
	if string(got) != "echo:x" {
		t.Errorf("reply = %q, want %q", got, "echo:x")
	}
}

func TestListenRPC_LiveSocket(t *testing.T) {
	sockPath := filepath.Join(shortXDGDir(t), "cog-rpc-live.sock")
	startEchoRPC(t, sockPath)

	_, err := hookipc.ListenRPC(context.Background(), sockPath, func(_ []byte) []byte { return nil }, nil)
	if !errors.Is(err, hookipc.ErrListenerOwned) {
		t.Errorf("ListenRPC with live owner: got %v, want ErrListenerOwned", err)
	}
}

func TestListenRPC_SocketPermissionsAndCleanup(t *testing.T) {
	sockPath := filepath.Join(shortXDGDir(t), "cog-rpc-perms.sock")
	cleanup := startEchoRPC(t, sockPath)

	info, err := os.Stat(sockPath)
	if err != nil {
		t.Fatalf("stat socket: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("socket permissions = %04o, want 0600", perm)
	}

	cleanup()
	cleanup()
	if _, err := os.Stat(sockPath); !os.IsNotExist(err) {
		t.Errorf("socket file should be removed after cleanup, got: %v", err)
	}
}

func TestStampPaneID_RoundTripsThroughPayload(t *testing.T) {
	stamped := hookipc.StampPaneID([]byte(`{"hook_event_name":"Stop","cwd":"/w"}`), "dev:terminal_2")

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(stamped, &fields); err != nil {
		t.Fatalf("stamped payload is not JSON: %v (%s)", err, stamped)
	}
	if got := hookipc.PaneID(fields); got != "dev:terminal_2" {
		t.Errorf("PaneID = %q, want dev:terminal_2", got)
	}
	if string(fields["cwd"]) != `"/w"` {
		t.Errorf("cwd = %s, want the original field kept", fields["cwd"])
	}
}

func TestStampPaneID_LeavesPayloadAloneWithoutPaneOrObject(t *testing.T) {
	for _, tc := range []struct{ payload, pane string }{
		{`{"hook_event_name":"Stop"}`, ""},
		{`not json`, "%3"},
		{`["array"]`, "%3"},
		{`null`, "%3"},
	} {
		if got := string(hookipc.StampPaneID([]byte(tc.payload), tc.pane)); got != tc.payload {
			t.Errorf("StampPaneID(%q, %q) = %q, want unchanged", tc.payload, tc.pane, got)
		}
	}
}

// decodeFields decodes a stamped payload, which must still be a JSON object.
func decodeFields(t *testing.T, payload []byte) map[string]json.RawMessage {
	t.Helper()

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		t.Fatalf("stamped payload is not a JSON object: %v", err)
	}
	return fields
}

// payloadWithText is a hook payload whose field key holds text.
func payloadWithText(t *testing.T, key, text string) []byte {
	t.Helper()

	payload, err := json.Marshal(map[string]string{"hook_event_name": "UserPromptSubmit", "cwd": "/w", key: text})
	if err != nil {
		t.Fatal(err)
	}
	return payload
}

func TestStampTurnFields_CutsLongTextAtRuneBoundary(t *testing.T) {
	// One ASCII byte puts the 16 KiB limit in the middle of a 2-byte rune.
	longText := "a" + strings.Repeat("é", 50*1024)

	for _, key := range []string{"prompt", "last_assistant_message"} {
		t.Run(key, func(t *testing.T) {
			fields := decodeFields(t, hookipc.StampTurnFields(payloadWithText(t, key, longText), ""))
			cut := hookipc.StringField(fields, key)

			if len(cut) > hookipc.MaxTurnTextBytes {
				t.Errorf("text has %d bytes, want %d at most", len(cut), hookipc.MaxTurnTextBytes)
			}
			if len(cut) < hookipc.MaxTurnTextBytes-utf8.UTFMax {
				t.Errorf("text has %d bytes, want the cut near the limit of %d", len(cut), hookipc.MaxTurnTextBytes)
			}
			if !utf8.ValidString(cut) {
				t.Error("cut text is not valid UTF-8")
			}
			if !strings.HasPrefix(longText, cut) {
				t.Error("cut text is not the start of the original text")
			}
			if got := hookipc.StringField(fields, "cwd"); got != "/w" {
				t.Errorf("cwd = %q, want the original field kept", got)
			}
		})
	}
}

func TestStampTurnFields_StampsEntrypoint(t *testing.T) {
	stamped := hookipc.StampTurnFields([]byte(`{"hook_event_name":"Stop","cwd":"/w"}`), "sdk-cli")

	fields := decodeFields(t, stamped)
	if got := hookipc.Entrypoint(fields); got != "sdk-cli" {
		t.Errorf("Entrypoint = %q, want sdk-cli", got)
	}
	if got := hookipc.StringField(fields, "cwd"); got != "/w" {
		t.Errorf("cwd = %q, want the original field kept", got)
	}
}

func TestStampTurnFields_LeavesPayloadAloneWithNothingToChange(t *testing.T) {
	textAtLimit := strings.Repeat("a", hookipc.MaxTurnTextBytes)

	for _, tc := range []struct{ name, payload, entrypoint string }{
		{"short text and no entrypoint", `{"hook_event_name":"UserPromptSubmit","prompt":"hi"}`, ""},
		{"text at the limit", string(payloadWithText(t, "prompt", textAtLimit)), ""},
		{"a reply that is not text", `{"hook_event_name":"Stop","last_assistant_message":{"title":"Fix the build"}}`, ""},
		{"not JSON", `not json`, "cli"},
		{"not an object", `["array"]`, "cli"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := string(hookipc.StampTurnFields([]byte(tc.payload), tc.entrypoint)); got != tc.payload {
				t.Errorf("StampTurnFields changed the payload to %q", got)
			}
		})
	}
}

func TestStringField_IsEmptyWithoutAString(t *testing.T) {
	fields := decodeFields(t, []byte(`{"text":"hi","null":null,"number":7,"object":{"a":"b"}}`))

	if got := hookipc.StringField(fields, "text"); got != "hi" {
		t.Errorf("StringField(text) = %q, want hi", got)
	}
	for _, key := range []string{"absent", "null", "number", "object"} {
		if got := hookipc.StringField(fields, key); got != "" {
			t.Errorf("StringField(%s) = %q, want empty", key, got)
		}
	}
}

// TestSendTurnHook_KeepsLargeTextBelowFrameLimit sends a payload that is
// above the frame limit of the listener: it arrives only if the text is cut.
func TestSendTurnHook_KeepsLargeTextBelowFrameLimit(t *testing.T) {
	sockPath := shortSockPath(t, "turn.sock")
	frames := make(chan []byte, 1)
	cleanup, err := hookipc.Listen(context.Background(), sockPath, func(raw []byte) { frames <- raw }, nil)
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	defer cleanup()

	aboveFrameLimit := strings.Repeat("a", 2<<20)
	payload := payloadWithText(t, "prompt", aboveFrameLimit)
	if err := hookipc.SendTurnHook(context.Background(), sockPath, bytes.NewReader(payload), "cli"); err != nil {
		t.Fatalf("SendTurnHook: %v", err)
	}

	select {
	case frame := <-frames:
		fields := decodeFields(t, frame)
		if got := len(hookipc.StringField(fields, "prompt")); got != hookipc.MaxTurnTextBytes {
			t.Errorf("prompt has %d bytes, want %d", got, hookipc.MaxTurnTextBytes)
		}
		if got := hookipc.Entrypoint(fields); got != "cli" {
			t.Errorf("Entrypoint = %q, want cli", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for the frame: the listener refused it")
	}
}
