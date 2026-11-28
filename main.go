// 飛行（自作ツールサーバーの外部ツール・Go）
//
// ゲームとサーバーのあいだに入る中継です。自作ツールサーバーのランチャー（0.3.0 から）は、このツールを選ぶと
// ゲームの行き先を自動でこのツールに向けて、本当のサーバーを環境変数 SELFMADE_SERVER、待つところを
// SELFMADE_RELAY_LISTEN で渡します（selfmade-tool.json の "relay": true）。
// 窓で f を押して Enter すると、ゲームの中でスペースを2回押して飛べるようになります（クリエイティブと同じ飛び方）。
package main

import (
	"bufio"
	"flag"
	"fmt"
	"net"
	"os"
	"strings"
)

const configFile = "server.txt"

func main() {
	// ランチャー（0.3.0 から）が渡す環境変数があれば、それを使う
	serverFlag := flag.String("server", os.Getenv("SELFMADE_SERVER"), "つなぐサーバー（例 localhost:25565）。なければ server.txt か、聞く")
	listen := flag.String("listen", envOr("SELFMADE_RELAY_LISTEN", "127.0.0.1:25570"), "ゲームを待つところ（このパソコンの中だけ）")
	startOn := flag.Bool("on", false, "はじめから飛行をオンにする")
	flag.Parse()

	in := bufio.NewScanner(os.Stdin)
	server := strings.TrimSpace(*serverFlag)
	if server == "" {
		server = loadServer(in)
	}
	if err := checkListen(*listen); err != nil {
		fmt.Println(err)
		waitEnter(in)
		return
	}

	fl := NewFlight(*startOn)
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		fmt.Printf("%s で待てません（ほかのものが使っているかもしれません）: %v\n", *listen, err)
		waitEnter(in)
		return
	}
	defer ln.Close()

	fmt.Println("飛行（自作ツールサーバー）")
	fmt.Printf("  サーバー：%s\n", server)
	if os.Getenv("SELFMADE_RELAY_LISTEN") != "" {
		fmt.Println("  ランチャーが、ゲームをこのツールに通しています（設定はいりません）")
	} else {
		fmt.Printf("  ランチャーの「入るサーバー」を %s にしてください（ランチャー 0.3.0 からは自動です）\n", *listen)
	}
	fmt.Println("  f：飛行のオン・オフ（オンのあいだ、スペースを2回押すと飛べます）  s：様子  q：終わる")
	fmt.Println("  ※空中でオフにすると落ちます。地面に降りてからオフにしてください")
	status(fl)

	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				fmt.Println("ゲームがつながりました")
				if err := Serve(fl, c, server); err != nil {
					fmt.Println("切れました:", err)
				} else {
					fmt.Println("ゲームが切れました")
				}
				fmt.Print("> ")
			}()
		}
	}()

	for {
		fmt.Print("> ")
		if !in.Scan() {
			return
		}
		switch strings.ToLower(strings.TrimSpace(in.Text())) {
		case "f":
			on := !fl.On()
			sent := fl.Set(on)
			status(fl)
			if sent == 0 {
				fmt.Println("  （遊んでいるゲームがないので、次に入ったときから効きます）")
			}
		case "s":
			status(fl)
		case "q":
			return
		case "":
		default:
			fmt.Println("f・s・q のどれかを入れてください")
		}
	}
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func status(fl *Flight) {
	if fl.On() {
		fmt.Println("飛行：オン（スペースを2回で飛ぶ・もう2回でやめる）")
	} else {
		fmt.Println("飛行：オフ")
	}
}

// loadServer は server.txt を読む。なければ聞いて、書いておく（作業フォルダの中だけ）
func loadServer(in *bufio.Scanner) string {
	if b, err := os.ReadFile(configFile); err == nil {
		if s := strings.TrimSpace(string(b)); s != "" {
			return s
		}
	}
	fmt.Print("つなぐサーバーを入れてください（例 desktop-xxxx.ts.net:25565。何も入れなければ localhost:25565）：")
	s := "localhost:25565"
	if in.Scan() {
		if t := strings.TrimSpace(in.Text()); t != "" {
			s = t
		}
	}
	if !strings.Contains(s, ":") {
		s += ":25565"
	}
	_ = os.WriteFile(configFile, []byte(s+"\n"), 0o644)
	fmt.Printf("%s に書いておきました（変えるときは消してください）\n", configFile)
	return s
}

// checkListen は、待つところがこのパソコンの中だけか確かめる（ほかの人からつながれないように）
func checkListen(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("待つところの形が正しくありません: %s", addr)
	}
	ip := net.ParseIP(host)
	if host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return fmt.Errorf("待つところは 127.0.0.1 などのこのパソコンの中だけにしてください: %s", addr)
	}
	return nil
}

func waitEnter(in *bufio.Scanner) {
	fmt.Println("Enter で終わります")
	in.Scan()
}
