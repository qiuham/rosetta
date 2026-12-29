// handoff 是测“换工作进程时不断流”的本地工具（不发任何真实请求）：假 Codex 上游 + 压测。手工用法：起 fakeup，
// 配置目录里平台 openai 的 base_url 指向它，rosetta serve <配置目录>，起 load，再 POST /api/system/restart
// 让主进程换工作进程，看 load 的失败和断流计数。两种模式：
//
//	go run ./test/handoff -mode fakeup -addr 127.0.0.1:18791 -gap 60ms
//	    假 Codex 上游：POST …/responses 回一条合成的流（约 50 个事件）；请求头 X-Test-Slow: 1 时每个事件隔 gap（长流），否则一口气发完。
//	go run ./test/handoff -mode load -addr 127.0.0.1:18790 -key <客户端 key> -dur 60s
//	    压测网关：8 个协程不停发非流式请求，16 个协程不停拉长流；每个结果和开始时取的参照比（状态 200、长度相同、
//	    流以 message_stop 结束），统计失败和断流。收到 SIGUSR1 打印一行当前计数。
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"rosetta/sdk/netguard"
	"rosetta/testsupport/fakecodex"
)

var (
	mode   = flag.String("mode", "", "fakeup | load")
	addr   = flag.String("addr", "", "fakeup：监听地址；load：网关地址")
	gap    = flag.Duration("gap", 30*time.Millisecond, "fakeup：长流的事件间隔")
	key    = flag.String("key", "", "load：客户端 key")
	dur    = flag.Duration("dur", time.Minute, "load：压多久")
	shortN = flag.Int("short", 8, "load：发非流式请求的协程数")
	longN  = flag.Int("long", 16, "load：拉长流的协程数")
)

func logf(f string, a ...any) {
	fmt.Fprintf(os.Stderr, "%s %s\n", time.Now().Format("15:04:05.000"), fmt.Sprintf(f, a...))
}

func main() {
	flag.Parse()
	switch *mode {
	case "fakeup":
		fakeUp()
	case "load":
		load()
	default:
		flag.Usage()
		os.Exit(2)
	}
}

type sseEv struct {
	Name string `json:"name"`
	Data string `json:"data"`
}

func fakeUp() {
	// 一条流：6 段文字，每段两个增量，约 50 个事件（fakecodex 合成，字段照真上游）。
	var items []fakecodex.Item
	for i := range 6 {
		items = append(items, fakecodex.MessageItem(fmt.Sprintf("msg_%d", i), strings.Repeat(fmt.Sprintf("第 %d 段回答。", i), 20)))
	}
	var evs []sseEv
	for _, e := range fakecodex.Stream("resp_handoff", items...).Events {
		evs = append(evs, sseEv{Name: e.Name, Data: e.Data})
	}
	var n atomic.Int64
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if !strings.HasSuffix(r.URL.Path, "/responses") {
			http.Error(w, `{"error":{"message":"假上游没有这个路径"}}`, http.StatusNotFound)
			return
		}
		n.Add(1)
		slow := r.Header.Get("X-Test-Slow") == "1"
		w.Header().Set("Content-Type", "text/event-stream")
		fl := w.(http.Flusher)
		for _, e := range evs {
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e.Name, e.Data)
			if slow {
				fl.Flush()
				time.Sleep(*gap)
			}
		}
	})
	logf("假上游 %s：一条流 %d 个事件，长流间隔 %v", *addr, len(evs), *gap)
	go func() {
		for range time.Tick(10 * time.Second) {
			logf("假上游已回 %d 个请求", n.Load())
		}
	}()
	_ = http.ListenAndServe(*addr, nil)
}

// loader 是压测的状态。
type loader struct {
	cl                         *http.Client
	bodies                     [][]byte // 非流式请求
	stream                     []byte   // 长流请求
	ref                        []int    // 每个非流式请求参照回复的长度
	refStream                  int
	reqOK, reqBad, stOK, stBad atomic.Int64
	mu                         sync.Mutex
	errs                       []string
}

func load() {
	tr := netguard.NewTransport() // 只连本机的 rosetta：不走代理
	tr.Proxy, tr.MaxIdleConnsPerHost = nil, 64
	l := &loader{cl: &http.Client{Transport: tr}}
	// 8 个不同的 Claude 请求（非流式）；长流用第一个改成流式。
	for i := range 8 {
		b, _ := json.Marshal(map[string]any{"model": "gpt-5.1-codex", "max_tokens": 1000, "stream": false,
			"messages": []any{map[string]any{"role": "user", "content": fmt.Sprintf("接班实测第 %d 个请求", i)}}})
		l.bodies = append(l.bodies, b)
	}
	l.stream = bytes.Replace(l.bodies[0], []byte(`"stream":false`), []byte(`"stream":true`), 1)
	l.refs()
	deadline := time.Now().Add(*dur)
	var stop atomic.Bool
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	go func() { <-sig; stop.Store(true) }()
	// SIGUSR1：打印一行当前计数（run.sh 按前后两次的差算每一段的失败数）。
	usr := make(chan os.Signal, 1)
	signal.Notify(usr, syscall.SIGUSR1)
	go func() {
		for range usr {
			logf("计数 %d %d %d %d", l.reqOK.Load(), l.reqBad.Load(), l.stOK.Load(), l.stBad.Load())
		}
	}()
	live := func() bool { return !stop.Load() && time.Now().Before(deadline) }
	go func() {
		for live() {
			time.Sleep(10 * time.Second)
			logf("进行中：请求 成功 %d 失败 %d；长流 完整 %d 断流或不对 %d", l.reqOK.Load(), l.reqBad.Load(), l.stOK.Load(), l.stBad.Load())
		}
	}()
	var wg sync.WaitGroup
	for g := 0; g < *shortN; g++ {
		wg.Go(func() {
			for i := g; live(); i++ {
				l.short(i % len(l.bodies))
			}
		})
	}
	for range *longN {
		wg.Go(func() {
			for live() {
				l.long()
			}
		})
	}
	wg.Wait()
	fmt.Printf("请求：成功 %d，失败 %d；长流：完整 %d，断流或不对 %d\n", l.reqOK.Load(), l.reqBad.Load(), l.stOK.Load(), l.stBad.Load())
	for _, e := range l.errs {
		fmt.Println("  " + e)
	}
	if l.reqBad.Load()+l.stBad.Load() > 0 {
		os.Exit(1)
	}
}

// do 发一个 Claude 请求；slow 时让假上游慢慢回（长流）。
func (l *loader) do(body []byte, slow bool) (int, []byte, error) {
	req, _ := http.NewRequest("POST", "http://"+*addr+"/v1/messages", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", *key)
	req.Header.Set("anthropic-version", "2023-06-01")
	if slow {
		req.Header.Set("X-Test-Slow", "1")
	}
	resp, err := l.cl.Do(req)
	if err != nil {
		return 0, nil, err
	}
	b, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return resp.StatusCode, b, err
}

// refs 取参照：每个请求和长流各发一次，记回复长度。取不到就退出。
func (l *loader) refs() {
	l.ref = make([]int, len(l.bodies))
	for i, b := range l.bodies {
		st, out, err := l.do(b, false)
		if err != nil || st != 200 {
			logf("取参照失败：%d %v %s", st, err, out)
			os.Exit(1)
		}
		l.ref[i] = len(out)
	}
	st, out, err := l.do(l.stream, true)
	if err != nil || st != 200 || !bytes.Contains(out, []byte("event: message_stop")) {
		logf("取参照流失败：%d %v %d 字节", st, err, len(out))
		os.Exit(1)
	}
	l.refStream = len(out)
	logf("参照：%d 个请求，长流 %d 字节", len(l.bodies), l.refStream)
}

func (l *loader) note(s string) {
	l.mu.Lock()
	if len(l.errs) < 30 {
		l.errs = append(l.errs, time.Now().Format("15:04:05.000")+" "+s)
	}
	l.mu.Unlock()
}

// short 发第 k 个非流式请求，和参照比。
func (l *loader) short(k int) {
	st, out, err := l.do(l.bodies[k], false)
	if err != nil || st != 200 || len(out) != l.ref[k] {
		l.reqBad.Add(1)
		l.note(fmt.Sprintf("请求：状态 %d，%d 字节（应为 %d），%v %.200s", st, len(out), l.ref[k], err, out))
		return
	}
	l.reqOK.Add(1)
}

// long 拉一条长流，和参照比。
func (l *loader) long() {
	st, out, err := l.do(l.stream, true)
	if err != nil || st != 200 || len(out) != l.refStream || !bytes.Contains(out, []byte("event: message_stop")) {
		l.stBad.Add(1)
		l.note(fmt.Sprintf("长流：状态 %d，%d 字节（应为 %d），%v", st, len(out), l.refStream, err))
		return
	}
	l.stOK.Add(1)
}
