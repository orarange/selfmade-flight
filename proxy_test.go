package main

import (
	"bufio"
	"bytes"
	"testing"
)

func TestVarInt(t *testing.T) {
	for _, v := range []int{0, 1, 127, 128, 255, 25565, 2097151, 2147483647, -1} {
		b := appendVarInt(nil, v)
		got, err := readVarInt(bytes.NewReader(b))
		if err != nil || got != v {
			t.Fatalf("%d → %v → %d (%v)", v, b, got, err)
		}
	}
}

func noCompression() int { return -1 }
func compression() int   { return 256 }

func read(t *testing.T, b []byte, th func() int) *frame {
	t.Helper()
	f, err := readFrame(bufio.NewReader(bytes.NewReader(b)), th)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestFrames(t *testing.T) {
	plain := encodeFrame(0x38, []byte{1, 2, 3}, -1)
	f := read(t, plain, noCompression)
	if f.id != 0x38 || !bytes.Equal(f.body, []byte{1, 2, 3}) || !bytes.Equal(f.bytes(), plain) {
		t.Fatalf("plain: %+v", f)
	}
	small := encodeFrame(0x38, []byte{9}, 256)
	f = read(t, small, compression)
	if f.compressed || f.id != 0x38 || !bytes.Equal(f.body, []byte{9}) {
		t.Fatalf("small: %+v", f)
	}
	// 圧縮されているもの（データの長さが 0 でない）は、中を見ずにそのまま
	inner := append(appendVarInt(nil, 300), 0xAA, 0xBB, 0xCC)
	big := append(appendVarInt(nil, len(inner)), inner...)
	f = read(t, big, compression)
	if !f.compressed || !bytes.Equal(f.bytes(), big) {
		t.Fatalf("big: %+v", f)
	}
	if _, err := readFrame(bufio.NewReader(bytes.NewReader(appendVarInt(nil, maxPacket+1))), noCompression); err == nil {
		t.Fatal("大きすぎるものを読んだ")
	}
}

// テスト用：ゲームに書かれたものを読む
type sink struct{ bytes.Buffer }

func (s *sink) frames(t *testing.T, th func() int) []*frame {
	t.Helper()
	r := bufio.NewReader(bytes.NewReader(s.Bytes()))
	var out []*frame
	for r.Buffered() > 0 || len(out) == 0 {
		if _, err := r.Peek(1); err != nil {
			break
		}
		f, err := readFrame(r, th)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, f)
	}
	s.Reset()
	return out
}

func handshake(next int) *frame {
	body := appendVarInt(nil, 767)
	body = appendVarInt(body, 9)
	body = append(body, []byte("localhost")...)
	body = append(body, 0x63, 0xDD)
	body = appendVarInt(body, next)
	return &frame{id: 0x00, body: body, raw: encodeFrame(0, body, -1)[1:]}
}

func fr(id int, body []byte, th int) *frame {
	b := encodeFrame(id, body, th)
	f, _ := readFrame(bufio.NewReader(bytes.NewReader(b)), func() int { return th })
	return f
}

// ログインから遊ぶところまで進める
func toPlay(t *testing.T, c *conn, out *sink) {
	t.Helper()
	mustClient(t, c, handshake(2))
	mustServer(t, c, fr(cbLoginSetCompression, appendVarInt(nil, 256), -1))
	if c.threshold != 256 {
		t.Fatal("圧縮に切り替わっていない")
	}
	mustServer(t, c, fr(cbLoginSuccess, []byte("ok"), 256))
	mustClient(t, c, fr(sbLoginAcknowledged, nil, 256))
	mustServer(t, c, fr(cbConfigFinish, nil, 256))
	mustClient(t, c, fr(sbConfigFinishAck, nil, 256))
	if c.cbState != statePlay || c.sbState != statePlay {
		t.Fatalf("遊ぶ状態になっていない: %d %d", c.cbState, c.sbState)
	}
	out.Reset()
}

func mustServer(t *testing.T, c *conn, f *frame) {
	t.Helper()
	if err := c.fromServer(f); err != nil {
		t.Fatal(err)
	}
}

func mustClient(t *testing.T, c *conn, f *frame) []byte {
	t.Helper()
	b, err := c.fromClient(f)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

var survival = Abilities{Flags: 0, FlySpeed: 0.05, FOV: 0.1}

func TestAbilitiesAreRewrittenOnlyWhenOn(t *testing.T) {
	out := &sink{}
	fl := NewFlight(false)
	c := newConn(fl, out)
	fl.add(c)
	toPlay(t, c, out)

	// オフ：そのまま
	mustServer(t, c, fr(cbPlayAbilities, survival.encode(), 256))
	got := out.frames(t, compression)
	a, _ := parseAbilities(got[0].body)
	if a.Flags != 0 {
		t.Fatalf("オフなのに書き換えた: %+v", a)
	}

	// オンにすると、すぐに「飛んでよい」を送る
	if fl.Set(true) != 1 {
		t.Fatal("遊んでいるゲームに送っていない")
	}
	got = out.frames(t, compression)
	a, _ = parseAbilities(got[0].body)
	if got[0].id != cbPlayAbilities || a.Flags != abilityAllowFly || a.FlySpeed != 0.05 {
		t.Fatalf("オン: %+v", a)
	}
	// サーバーが送り直したもの（生き返ったときなど）も書き換える
	mustServer(t, c, fr(cbPlayAbilities, survival.encode(), 256))
	a, _ = parseAbilities(out.frames(t, compression)[0].body)
	if a.Flags != abilityAllowFly {
		t.Fatalf("送り直し: %+v", a)
	}
	// ほかのパケットは1バイトも変えない
	other := fr(0x27, []byte{1, 2, 3, 4}, 256)
	mustServer(t, c, other)
	if !bytes.Equal(out.frames(t, compression)[0].raw, other.raw) {
		t.Fatal("ほかのパケットを変えた")
	}

	// オフにすると、飛んでいる印も消して送る
	fl.Set(false)
	a, _ = parseAbilities(out.frames(t, compression)[0].body)
	if a.Flags != 0 {
		t.Fatalf("オフ: %+v", a)
	}
}

func TestOnGroundWhileFlying(t *testing.T) {
	out := &sink{}
	fl := NewFlight(true)
	c := newConn(fl, out)
	toPlay(t, c, out)
	pos := make([]byte, 25) // x, y, z（8バイトずつ）と、地面にいるか
	// 飛んでいないときは、そのまま
	b := mustClient(t, c, fr(sbPlayPos, pos, 256))
	if f := read(t, b, compression); f.body[24] != 0 {
		t.Fatal("飛んでいないのに書き換えた")
	}
	// ゲームが「飛んでいる」と送ってきたら、移動は「地面にいる」にする
	mustClient(t, c, fr(sbPlayAbilities, []byte{abilityFlying}, 256))
	b = mustClient(t, c, fr(sbPlayPos, pos, 256))
	if f := read(t, b, compression); f.id != sbPlayPos || f.body[24] != 1 || len(f.body) != 25 {
		t.Fatalf("飛んでいるとき: %+v", f)
	}
	b = mustClient(t, c, fr(sbPlayOnGround, []byte{0}, 256))
	if f := read(t, b, compression); f.body[0] != 1 {
		t.Fatal("On Ground")
	}
	// 降りたら、そのまま
	mustClient(t, c, fr(sbPlayAbilities, []byte{0}, 256))
	b = mustClient(t, c, fr(sbPlayPos, pos, 256))
	if f := read(t, b, compression); f.body[24] != 0 {
		t.Fatal("降りたのに書き換えた")
	}
}

func TestConfigurationRoundTrip(t *testing.T) {
	out := &sink{}
	fl := NewFlight(true)
	c := newConn(fl, out)
	toPlay(t, c, out)
	// 遊んでいる途中で設定の段階に戻ったら、Player Abilities の番号は別の意味なので書き換えない
	mustServer(t, c, fr(cbPlayStartConfig, nil, 256))
	mustClient(t, c, fr(sbPlayConfigAck, nil, 256))
	out.Reset()
	same := fr(cbPlayAbilities, survival.encode(), 256)
	mustServer(t, c, same)
	if !bytes.Equal(out.frames(t, compression)[0].raw, same.raw) {
		t.Fatal("設定の段階で書き換えた")
	}
	mustServer(t, c, fr(cbConfigFinish, nil, 256))
	mustClient(t, c, fr(sbConfigFinishAck, nil, 256))
	if c.cbState != statePlay || c.sbState != statePlay {
		t.Fatal("遊ぶ状態に戻っていない")
	}
}

func TestStatusPingIsUntouched(t *testing.T) {
	out := &sink{}
	c := newConn(NewFlight(true), out)
	mustClient(t, c, handshake(1))
	if c.sbState != stateStatus {
		t.Fatal("status")
	}
	resp := fr(0x00, []byte("{}"), -1)
	mustServer(t, c, resp)
	if !bytes.Equal(out.frames(t, noCompression)[0].raw, resp.raw) {
		t.Fatal("status を変えた")
	}
}

func TestListenOnlyLocal(t *testing.T) {
	for _, ok := range []string{"127.0.0.1:25570", "localhost:1", "[::1]:25570"} {
		if checkListen(ok) != nil {
			t.Fatal(ok)
		}
	}
	for _, bad := range []string{"0.0.0.0:25570", "192.168.0.2:25570", ":25570", "nope"} {
		if checkListen(bad) == nil {
			t.Fatal(bad)
		}
	}
}
