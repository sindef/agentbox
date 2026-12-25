package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: goalctl <sleep <dur|cron> [reason]|wake [msg]|done [summary]|status>")
		os.Exit(2)
	}
	proxyURL, token := loadCreds()
	if proxyURL == "" || token == "" {
		fmt.Fprintln(os.Stderr, "missing AGENTBOX_PROXY_URL or AGENTBOX_TOKEN")
		os.Exit(1)
	}
	proxyURL = strings.TrimSuffix(proxyURL, "/")
	cmd := os.Args[1]
	switch cmd {
	case "sleep":
		if len(os.Args) < 3 {
			fmt.Fprintln(os.Stderr, "usage: goalctl sleep <duration|cron> [reason]")
			os.Exit(2)
		}
		spec := os.Args[2]
		reason := strings.Join(os.Args[3:], " ")
		doJSON(http.MethodPost, proxyURL+"/_goalctl/sleep", token, map[string]string{"spec": spec, "reason": reason})
	case "wake":
		msg := strings.Join(os.Args[2:], " ")
		doJSON(http.MethodPost, proxyURL+"/_goalctl/wake", token, map[string]string{"message": msg})
	case "done":
		summary := strings.Join(os.Args[2:], " ")
		doJSON(http.MethodPost, proxyURL+"/_goalctl/done", token, map[string]string{"summary": summary})
	case "status":
		doJSON(http.MethodGet, proxyURL+"/_goalctl/status", token, nil)
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n", cmd)
		os.Exit(2)
	}
}

func loadCreds() (string, string) {
	pURL := strings.TrimSpace(os.Getenv("AGENTBOX_PROXY_URL"))
	tok := strings.TrimSpace(os.Getenv("AGENTBOX_TOKEN"))
	if pURL != "" && tok != "" {
		return pURL, tok
	}
	f, err := os.Open("/run/agentbox/env")
	if err != nil {
		return pURL, tok
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(strings.TrimPrefix(sc.Text(), "export "))
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		if k == "AGENTBOX_PROXY_URL" && pURL == "" {
			pURL = v
		}
		if k == "AGENTBOX_TOKEN" && tok == "" {
			tok = v
		}
	}
	return pURL, tok
}

func doJSON(method, url, token string, payload any) {
	var body io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, url, body)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		fmt.Fprintln(os.Stderr, strings.TrimSpace(string(out)))
		os.Exit(1)
	}
	fmt.Println(strings.TrimSpace(string(out)))
}
