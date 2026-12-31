// Package browser는 사람이 로그인해 둔 Chrome으로 화면을 읽는다. 로그인해야 보이거나, 브라우저가 아닌 접속을 막는 곳에 쓴다.
package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"time"

	"golang.org/x/net/websocket"
)

// ErrStuck은 로그인이 풀렸거나 사이트가 막아서 사람이 브라우저를 봐야 한다는 뜻이다.
var ErrStuck = errors.New("로그인이 풀렸거나 사이트가 막았다")

// Read는 새 탭에서 page를 열어 js의 결과를 out에 담고 탭을 닫는다. chrome은 원격 디버깅 주소다(http://browser:9223).
// js는 화면이 아직 열리는 중이면 null을, 사람이 봐야 하면 {stuck: true}를 준다. 1분 안에 답이 없어도 사람이 봐야 한다고 본다.
func Read(ctx context.Context, chrome, page, js string, out any) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	ws, err := dial(ctx, chrome)
	if err != nil {
		return err
	}
	defer ws.Close()
	c := &client{ws: ws}
	var tab struct {
		ID string `json:"targetId"`
	}
	// 뒤에서 연다. 앞에 띄우면 원격 화면에서 로그인하던 사람의 화면을 가린다
	if err := c.call("Target.createTarget", map[string]any{"url": page, "background": true}, &tab); err != nil {
		return err
	}
	defer func() {
		c.session = ""
		ws.SetDeadline(time.Now().Add(5 * time.Second)) // 시간이 다 되어 끝났어도 탭은 닫는다
		c.call("Target.closeTarget", tab, &struct{}{})
	}()
	var attached struct{ SessionID string }
	if err := c.call("Target.attachToTarget", map[string]any{"targetId": tab.ID, "flatten": true}, &attached); err != nil {
		return err
	}
	c.session = attached.SessionID
	for {
		var reply struct {
			Result struct{ Value *json.RawMessage } // null이면 nil이다
		}
		err := c.call("Runtime.evaluate", map[string]any{"expression": js, "awaitPromise": true, "returnByValue": true}, &reply)
		var refused *refusal // 화면을 옮기는 사이에 물으면 거절한다. 아직 열리는 중이라는 뜻이다
		if err != nil && !errors.As(err, &refused) && !errors.Is(err, os.ErrDeadlineExceeded) {
			return err
		}
		if value := reply.Result.Value; value != nil {
			var state struct{ Stuck bool }
			if err := json.Unmarshal(*value, &state); err != nil {
				return err
			}
			if state.Stuck {
				return ErrStuck
			}
			return json.Unmarshal(*value, out)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("화면이 열리지 않음(%s): %w", page, ErrStuck)
		case <-time.After(time.Second):
		}
	}
}

func dial(ctx context.Context, chrome string) (*websocket.Conn, error) {
	host, err := url.Parse(chrome)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, chrome+"/json/version", nil)
	if err != nil {
		return nil, err
	}
	req.Host = "localhost" // Chrome은 IP나 localhost가 아닌 이름으로 부르면 거절한다
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	var version struct{ WebSocketDebuggerURL string }
	if err := json.NewDecoder(res.Body).Decode(&version); err != nil {
		return nil, err
	}
	config, err := websocket.NewConfig(version.WebSocketDebuggerURL, "http://localhost")
	if err != nil {
		return nil, err
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", host.Host)
	if err != nil {
		return nil, err
	}
	deadline, _ := ctx.Deadline()
	conn.SetDeadline(deadline)
	ws, err := websocket.NewClient(config, conn)
	if err != nil {
		conn.Close()
	}
	return ws, err
}

// client는 Chrome과 주고받는 연결이다. session이 있으면 그 탭에 말한다.
type client struct {
	ws      *websocket.Conn
	session string
	id      int
}

type request struct {
	ID      int    `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params"`
	Session string `json:"sessionId,omitempty"`
}

// refusal은 Chrome이 요청을 받고 거절한 것이다. 연결이 끊긴 것과 다르다.
type refusal struct{ Message string }

func (r *refusal) Error() string { return "Chrome이 거절함: " + r.Message }

func (c *client) call(method string, params, out any) error {
	c.id++
	if err := websocket.JSON.Send(c.ws, request{c.id, method, params, c.session}); err != nil {
		return err
	}
	for {
		var reply struct {
			ID     int
			Result json.RawMessage
			Error  *refusal
		}
		if err := websocket.JSON.Receive(c.ws, &reply); err != nil {
			return err
		}
		if reply.ID != c.id { // 묻지 않은 소식도 섞여 온다
			continue
		}
		if reply.Error != nil {
			return reply.Error
		}
		return json.Unmarshal(reply.Result, out)
	}
}
