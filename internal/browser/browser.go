// Package browser는 사람이 로그인해 둔 Chrome으로 화면을 읽는다. 로그인해야 보이거나, 브라우저가 아닌 접속을 막는 곳에 쓴다.
package browser

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"time"

	"golang.org/x/net/websocket"
)

// ErrStuck은 로그인이 풀렸거나 사이트가 막아서 사람이 브라우저를 봐야 한다는 뜻이다.
var ErrStuck = errors.New("로그인이 풀렸거나 사이트가 막았다")

// Read는 새 탭에서 page를 열어 js의 결과를 out에 담고 탭을 닫는다. chrome은 원격 디버깅 주소다(http://browser:9223).
// js는 화면이 아직 열리는 중이면 null을, 사람이 봐야 하면 {stuck: true}를 준다.
func Read(ctx context.Context, chrome, page, js string, out any) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	host, err := url.Parse(chrome)
	if err != nil {
		return err
	}
	var tab struct{ ID string }
	call := func(ctx context.Context, method, path string) error {
		req, err := http.NewRequestWithContext(ctx, method, chrome+path, nil)
		if err != nil {
			return err
		}
		req.Host = "localhost" // Chrome은 IP나 localhost가 아닌 이름으로 부르면 거절한다
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		if method == http.MethodPut {
			return json.NewDecoder(res.Body).Decode(&tab)
		}
		return nil
	}
	if err := call(ctx, http.MethodPut, "/json/new?"+url.QueryEscape(page)); err != nil {
		return err
	}
	defer call(context.WithoutCancel(ctx), http.MethodGet, "/json/close/"+tab.ID)

	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", host.Host)
	if err != nil {
		return err
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	conn.SetDeadline(deadline)
	config, err := websocket.NewConfig("ws://localhost/devtools/page/"+tab.ID, "http://localhost")
	if err != nil {
		return err
	}
	ws, err := websocket.NewClient(config, conn)
	if err != nil {
		return err
	}
	for try := 1; ; try++ {
		value, err := evaluate(ws, try, js)
		if err != nil {
			return err
		}
		if value != nil {
			var state struct{ Stuck bool }
			if err := json.Unmarshal(value, &state); err != nil {
				return err
			}
			if state.Stuck {
				return ErrStuck
			}
			return json.Unmarshal(value, out)
		}
		select {
		case <-ctx.Done():
			return errors.New("화면이 열리지 않는다: " + page)
		case <-time.After(time.Second):
		}
	}
}

// evaluate는 화면이 아직 열리는 중이면 nil을 준다. 이동하는 사이에 부르면 Chrome이 오류를 주는데, 그것도 같은 뜻이다.
func evaluate(ws *websocket.Conn, id int, js string) (json.RawMessage, error) {
	err := websocket.JSON.Send(ws, map[string]any{"id": id, "method": "Runtime.evaluate",
		"params": map[string]any{"expression": js, "awaitPromise": true, "returnByValue": true}})
	if err != nil {
		return nil, err
	}
	for {
		var reply struct {
			ID     int
			Result struct {
				Result struct{ Value *json.RawMessage } // null이면 nil이다
			}
		}
		if err := websocket.JSON.Receive(ws, &reply); err != nil {
			return nil, err
		}
		if reply.ID != id {
			continue
		}
		if reply.Result.Result.Value == nil {
			return nil, nil
		}
		return *reply.Result.Result.Value, nil
	}
}
