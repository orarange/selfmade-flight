package main

import (
	"bufio"
	"bytes"
	"io"
	"net"
	"testing"
	"time"
)

// オンラインモードのサーバー：Encryption Request の後は、どちら向きも1バイトも変えずに渡すこと
func TestEncryptedConnectionsArePassedThroughUntouched(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	// 暗号化されたふりのバイト列（長さの形として読むと、おかしな値になるもの）
	fromServer := []byte{0xFF, 0xFF, 0xFF, 0xFF, 0x7F, 0x00, 0x13, 0x37, 0x80, 0x80}
	fromClient := []byte{0x80, 0x80, 0x80, 0x80, 0x80, 0x01, 0x02, 0xFE}
	encReq := encodeFrame(cbLoginEncryption, []byte("server-key-and-token"), -1)
	encResp := encodeFrame(sbLoginEncryption, []byte("encrypted-secret"), -1)

	gotByServer := make(chan []byte, 1)
	go func() {
		s, err := ln.Accept()
		if err != nil {
			return
		}
		defer s.Close()
		r := bufio.NewReader(s)
		// Handshake と Login Start を読む
		for i := 0; i < 2; i++ {
			if _, err := readFrame(r, func() int { return -1 }); err != nil {
				return
			}
		}
		s.Write(encReq)
		// Encryption Response（暗号化されていない）を読んで、その後の暗号化されたバイト列を読む
		f, err := readFrame(r, func() int { return -1 })
		if err != nil || f.id != sbLoginEncryption {
			return
		}
		buf := make([]byte, len(fromClient))
		if _, err := io.ReadFull(r, buf); err != nil {
			return
		}
		s.Write(fromServer)
		gotByServer <- buf
		time.Sleep(200 * time.Millisecond)
	}()

	game, proxySide := net.Pipe()
	fl := NewFlight(true)
	go Serve(fl, proxySide, ln.Addr().String())

	game.SetDeadline(time.Now().Add(5 * time.Second))
	game.Write(handshake(2).bytes())
	game.Write(encodeFrame(0x00, []byte("login-start"), -1))
	r := bufio.NewReader(game)
	f, err := readFrame(r, func() int { return -1 })
	if err != nil || f.id != cbLoginEncryption {
		t.Fatalf("Encryption Request が届かない: %v", err)
	}
	game.Write(encResp)
	game.Write(fromClient)
	select {
	case got := <-gotByServer:
		if !bytes.Equal(got, fromClient) {
			t.Fatalf("ゲーム → サーバーを変えた: %x", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("サーバーに届かない")
	}
	got := make([]byte, len(fromServer))
	if _, err := io.ReadFull(r, got); err != nil || !bytes.Equal(got, fromServer) {
		t.Fatalf("サーバー → ゲームを変えた: %x (%v)", got, err)
	}
	// 暗号化されたつなぎには、飛行の知らせも送らない
	if fl.Set(false) != 0 {
		t.Fatal("暗号化されたつなぎに書き込んだ")
	}
	game.Close()
}
