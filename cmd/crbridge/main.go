// crbridge is the small bridge of ruling B85: it runs inside the engine's AppContainer and Job Object beside Strata's
// server, listens on a Unix socket in the container's own folder, and passes the agent's requests to Strata's port on
// 127.0.0.1, which only processes in the same container can reach (docs/strata-spike.md, section D2). The agent talks to the
// socket exactly as it talks to llama-server's, with the same check that the socket belongs to the process it started.
//
//	crbridge <socket path> <port>
//
// It passes only what the agent itself asks: GET /health, GET /v1/models and POST /v1/chat/completions, with no query string.
// Strata's other routes (its web page, /props, /metrics, /slots, /v1/telemetry, /v1/messages) answer 404 here. It logs no
// request and no body, and it starts nothing.
package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: crbridge <socket path> <port>")
		os.Exit(2)
	}
	if err := run(os.Args[1], os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, "crbridge:", err)
		os.Exit(1)
	}
}

func run(socket, portArg string) error {
	port, err := strconv.Atoi(portArg)
	if err != nil || port < 1024 || port > 65535 {
		return fmt.Errorf("bad port")
	}
	if !strings.HasSuffix(strings.ToLower(socket), ".sock") {
		return fmt.Errorf("the socket path must end in .sock")
	}
	os.Remove(socket) // a stale socket file of an earlier start
	l, err := net.Listen("unix", socket)
	if err != nil {
		return err
	}
	return http.Serve(l, Handler(port))
}

// allowed are the only requests passed on: the ones the agent's relay and its health check make.
var allowed = map[string]string{"/health": http.MethodGet, "/v1/models": http.MethodGet, "/v1/chat/completions": http.MethodPost}

// Handler passes the allowed requests to 127.0.0.1:port and streams the answers back as they come. A client that goes away
// ends the request to Strata, which is how a cancel reaches it.
func Handler(port int) http.Handler {
	target := &url.URL{Scheme: "http", Host: "127.0.0.1:" + strconv.Itoa(port)}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target)
			r.Out.URL.Path, r.Out.URL.RawPath, r.Out.URL.RawQuery = r.In.URL.Path, "", ""
			r.Out.Host = target.Host
		},
		Transport: &http.Transport{
			Proxy:             nil, // never a proxy: the container has no network but loopback
			DisableKeepAlives: true,
			DialContext:       (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		},
		FlushInterval: -1,                         // every piece of a streamed answer at once
		ErrorLog:      log.New(io.Discard, "", 0), // nothing about a request is written anywhere
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if r.Context().Err() == context.Canceled {
				return
			}
			http.Error(w, `{"error":{"message":"the engine did not answer"}}`, http.StatusBadGateway)
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if m, ok := allowed[r.URL.Path]; !ok || m != r.Method || r.URL.RawQuery != "" {
			http.Error(w, `{"error":{"message":"not found"}}`, http.StatusNotFound)
			return
		}
		proxy.ServeHTTP(w, r)
	})
}
