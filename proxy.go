package main

// Minecraft 1.21.1（プロトコル 767）の中継。ゲームとサーバーのあいだに入って、パケットをほぼそのまま渡す。
//
// 書き換えるのは次だけ（どれも小さいパケットで、圧縮されない大きさ）:
//   - サーバー → ゲーム「Player Abilities」：飛行がオンなら「飛んでよい」の印（0x04）を足す
//   - ゲーム → サーバー「移動」：飛行がオンで、ゲームが飛んでいるあいだは「地面にいる」にする
//     （サーバーは飛んでいることを知らないので、そのままだと着地で落下のダメージを受けるため）
//
// 飛行が使えるのは、オフラインモード（暗号化なし）のサーバーだけ。オンラインモードのサーバーは、ログインの途中で
// 暗号化を始める（Encryption Request）。そのときは、それ以降は何も読まず、何も変えずに、バイト列をそのまま渡すだけにする。
// 暗号化を解くには Minecraft のアカウントのトークンが要るので、このツールは解かない。

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"sync"
)

const (
	stateHandshake = iota
	stateStatus
	stateLogin
	stateConfig
	statePlay
)

// パケットの番号（1.21.1）
const (
	cbLoginSetCompression = 0x03
	cbLoginSuccess        = 0x02
	cbLoginEncryption     = 0x01
	sbLoginAcknowledged   = 0x03
	sbLoginEncryption     = 0x01
	cbConfigFinish        = 0x03
	sbConfigFinishAck     = 0x03
	cbPlayStartConfig     = 0x69
	sbPlayConfigAck       = 0x0C
	cbPlayAbilities       = 0x38
	sbPlayAbilities       = 0x23
	sbPlayPos             = 0x1A
	sbPlayPosRot          = 0x1B
	sbPlayRot             = 0x1C
	sbPlayOnGround        = 0x1D

	abilityFlying    = 0x02
	abilityAllowFly  = 0x04
	maxPacket        = 1 << 21
	compressionUnset = -1
)

var errTooBig = errors.New("パケットが大きすぎます")

// ---------- 数の読み書き ----------

func readVarInt(r io.ByteReader) (int, error) {
	var v uint32
	for shift := 0; shift < 35; shift += 7 {
		b, err := r.ReadByte()
		if err != nil {
			return 0, err
		}
		v |= uint32(b&0x7F) << shift
		if b&0x80 == 0 {
			return int(int32(v)), nil
		}
	}
	return 0, errors.New("数の形が正しくありません")
}

func appendVarInt(buf []byte, v int) []byte {
	u := uint32(int32(v))
	for {
		if u&^0x7F == 0 {
			return append(buf, byte(u))
		}
		buf = append(buf, byte(u&0x7F|0x80))
		u >>= 7
	}
}

// ---------- パケットのかたまり ----------

// frame は、届いたパケット1つ（長さの後ろの中身）。compressed なら id は読んでいない
type frame struct {
	raw        []byte // 長さの後ろの中身（そのまま渡すとき用）
	compressed bool   // 圧縮されている（書き換えない）
	id         int
	body       []byte // id の後ろ
}

// readFrame はパケットを1つ読む。threshold は、パケットが届いてから聞く（-1 なら圧縮なし）。
// 圧縮に切り替わる前に読み始めて、切り替わった後のパケットが届くことがあるため
func readFrame(r *bufio.Reader, threshold func() int) (*frame, error) {
	n, err := readVarInt(r)
	if err != nil {
		return nil, err
	}
	if n <= 0 || n > maxPacket {
		return nil, errTooBig
	}
	raw := make([]byte, n)
	if _, err := io.ReadFull(r, raw); err != nil {
		return nil, err
	}
	f := &frame{raw: raw}
	br := bytes.NewReader(raw)
	if threshold() >= 0 {
		dataLen, err := readVarInt(br)
		if err != nil {
			return nil, err
		}
		if dataLen != 0 {
			f.compressed = true
			return f, nil
		}
	}
	id, err := readVarInt(br)
	if err != nil {
		return nil, err
	}
	f.id = id
	f.body = raw[len(raw)-br.Len():]
	return f, nil
}

// encodeFrame は、圧縮しないパケットを作る（小さいパケットだけに使う）
func encodeFrame(id int, body []byte, threshold int) []byte {
	var inner []byte
	if threshold >= 0 {
		inner = appendVarInt(inner, 0)
	}
	inner = appendVarInt(inner, id)
	inner = append(inner, body...)
	out := appendVarInt(nil, len(inner))
	return append(out, inner...)
}

func (f *frame) bytes() []byte {
	out := appendVarInt(nil, len(f.raw))
	return append(out, f.raw...)
}

// ---------- 飛行の状態（全部の接続で共有） ----------

// Abilities はサーバーが最後に送ってきた Player Abilities
type Abilities struct {
	Flags    byte
	FlySpeed float32
	FOV      float32
}

func parseAbilities(b []byte) (Abilities, bool) {
	if len(b) != 9 {
		return Abilities{}, false
	}
	return Abilities{
		Flags:    b[0],
		FlySpeed: math.Float32frombits(binary.BigEndian.Uint32(b[1:5])),
		FOV:      math.Float32frombits(binary.BigEndian.Uint32(b[5:9])),
	}, true
}

func (a Abilities) encode() []byte {
	b := make([]byte, 9)
	b[0] = a.Flags
	binary.BigEndian.PutUint32(b[1:5], math.Float32bits(a.FlySpeed))
	binary.BigEndian.PutUint32(b[5:9], math.Float32bits(a.FOV))
	return b
}

// Flight は、飛行がオンかと、今つながっているゲーム
type Flight struct {
	mu    sync.Mutex
	on    bool
	conns map[*conn]bool
}

func NewFlight(on bool) *Flight {
	return &Flight{on: on, conns: map[*conn]bool{}}
}

func (fl *Flight) On() bool {
	fl.mu.Lock()
	defer fl.mu.Unlock()
	return fl.on
}

// Set は飛行のオン・オフを変えて、遊んでいるゲームにすぐ知らせる
func (fl *Flight) Set(on bool) int {
	fl.mu.Lock()
	fl.on = on
	list := make([]*conn, 0, len(fl.conns))
	for c := range fl.conns {
		list = append(list, c)
	}
	fl.mu.Unlock()
	sent := 0
	for _, c := range list {
		if c.pushAbilities(on) {
			sent++
		}
	}
	return sent
}

func (fl *Flight) add(c *conn) {
	fl.mu.Lock()
	fl.conns[c] = true
	fl.mu.Unlock()
}

func (fl *Flight) remove(c *conn) {
	fl.mu.Lock()
	delete(fl.conns, c)
	fl.mu.Unlock()
}

// ---------- 1つの接続 ----------

type conn struct {
	flight *Flight

	mu        sync.Mutex // ゲームへの書き込みと、下の値
	toClient  io.Writer
	threshold int // ゲーム → サーバー と サーバー → ゲーム で同じ
	cbState   int // サーバー → ゲーム の状態
	sbState   int // ゲーム → サーバー の状態
	server    Abilities
	haveAbil  bool
	raw       bool // 暗号化が始まった。ここからは、そのまま渡すだけ
	flying    bool // ゲームが飛んでいる（ゲームが送ってきた Player Abilities）
}

func (c *conn) isRaw() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.raw
}

func (c *conn) currentThreshold() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.threshold
}

func newConn(fl *Flight, toClient io.Writer) *conn {
	return &conn{flight: fl, toClient: toClient, threshold: compressionUnset}
}

func (c *conn) clientAbilities(on bool) Abilities {
	a := c.server
	if on {
		a.Flags |= abilityAllowFly
	} else if a.Flags&abilityAllowFly == 0 {
		a.Flags &^= abilityFlying
	}
	return a
}

// pushAbilities は、遊んでいるゲームに Player Abilities を送り直す
func (c *conn) pushAbilities(on bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cbState != statePlay || !c.haveAbil {
		return false
	}
	if !on {
		c.flying = false
	}
	_, err := c.toClient.Write(encodeFrame(cbPlayAbilities, c.clientAbilities(on).encode(), c.threshold))
	return err == nil
}

// fromServer は、サーバー → ゲームのパケット1つを見て、ゲームに書く
func (c *conn) fromServer(f *frame) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := f.bytes()
	if !f.compressed {
		switch {
		case c.cbState == stateLogin && f.id == cbLoginSetCompression:
			// この後から圧縮の形になる（ゲームもこれを読んでから切り替える）
			t, err := readVarInt(bytes.NewReader(f.body))
			if err != nil {
				return err
			}
			c.threshold = t // ゲームに渡す前に切り替える（ゲームの返事は、もう圧縮の形で来る）
			_, err = c.toClient.Write(out)
			return err
		case c.cbState == stateLogin && f.id == cbLoginEncryption:
			c.raw = true
		case c.cbState == stateLogin && f.id == cbLoginSuccess:
			c.cbState = stateConfig
		case c.cbState == stateConfig && f.id == cbConfigFinish:
			c.cbState = statePlay
		case c.cbState == statePlay && f.id == cbPlayStartConfig:
			c.cbState = stateConfig
		case c.cbState == statePlay && f.id == cbPlayAbilities:
			if a, ok := parseAbilities(f.body); ok {
				c.server, c.haveAbil = a, true
				out = encodeFrame(cbPlayAbilities, c.clientAbilities(c.flight.On()).encode(), c.threshold)
			}
		}
	}
	_, err := c.toClient.Write(out)
	return err
}

// fromClient は、ゲーム → サーバーのパケット1つを見て、サーバーに渡すものを返す
func (c *conn) fromClient(f *frame) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if f.compressed {
		return f.bytes(), nil
	}
	switch c.sbState {
	case stateHandshake:
		if f.id == 0x00 {
			next, err := handshakeNext(f.body)
			if err != nil {
				return nil, err
			}
			switch next {
			case 1:
				c.sbState, c.cbState = stateStatus, stateStatus
			case 2, 3:
				c.sbState, c.cbState = stateLogin, stateLogin
			}
		}
	case stateLogin:
		if f.id == sbLoginAcknowledged {
			c.sbState = stateConfig
		}
	case stateConfig:
		if f.id == sbConfigFinishAck {
			c.sbState = statePlay
		}
	case statePlay:
		switch f.id {
		case sbPlayConfigAck:
			c.sbState = stateConfig
		case sbPlayAbilities:
			if len(f.body) == 1 {
				c.flying = f.body[0]&abilityFlying != 0
			}
		case sbPlayPos, sbPlayPosRot, sbPlayRot, sbPlayOnGround:
			if c.flying && c.flight.On() && len(f.body) > 0 && f.body[len(f.body)-1] == 0 {
				body := append([]byte(nil), f.body...)
				body[len(body)-1] = 1
				return encodeFrame(f.id, body, c.threshold), nil
			}
		}
	}
	return f.bytes(), nil
}

// sbAfterEncryption は、ゲームが暗号化の返事を送り終えたか（この後のゲームのバイト列は暗号化されている）
func (c *conn) sbAfterEncryption(f *frame) bool {
	return !f.compressed && f.id == sbLoginEncryption
}

// handshakeNext は Handshake の「次の状態」を読む
func handshakeNext(body []byte) (int, error) {
	r := bytes.NewReader(body)
	if _, err := readVarInt(r); err != nil { // プロトコルの版
		return 0, err
	}
	n, err := readVarInt(r) // サーバーの住所の長さ
	if err != nil || n < 0 || n > 255*3 {
		return 0, errors.New("Handshake の形が正しくありません")
	}
	if _, err := r.Seek(int64(n)+2, io.SeekCurrent); err != nil {
		return 0, err
	}
	return readVarInt(r)
}

// Serve は、ゲームからの接続1つを、サーバーにつないで中継する
func Serve(fl *Flight, client net.Conn, serverAddr string) error {
	defer client.Close()
	server, err := net.Dial("tcp", serverAddr)
	if err != nil {
		return fmt.Errorf("サーバー %s につながりません: %w", serverAddr, err)
	}
	defer server.Close()
	c := newConn(fl, client)
	fl.add(c)
	defer fl.remove(c)

	done := make(chan error, 2)
	go func() { // サーバー → ゲーム
		r := bufio.NewReaderSize(server, 64*1024)
		for {
			f, err := readFrame(r, c.currentThreshold)
			if err != nil {
				done <- err
				return
			}
			if err := c.fromServer(f); err != nil {
				done <- err
				return
			}
			if c.isRaw() {
				fmt.Println("このサーバーは暗号化（オンラインモード）なので、飛行は使えません。そのまま中継します")
				_, err := io.Copy(client, r)
				done <- err
				return
			}
		}
	}()
	go func() { // ゲーム → サーバー
		r := bufio.NewReaderSize(client, 64*1024)
		for {
			f, err := readFrame(r, c.currentThreshold)
			if err != nil {
				done <- err
				return
			}
			out, err := c.fromClient(f)
			if err != nil {
				done <- err
				return
			}
			if _, err := server.Write(out); err != nil {
				done <- err
				return
			}
			// 暗号化の返事（Encryption Response）までは暗号化されていない。その後は、そのまま渡す
			if c.isRaw() && c.sbAfterEncryption(f) {
				_, err := io.Copy(server, r)
				done <- err
				return
			}
		}
	}()
	err = <-done
	if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}
