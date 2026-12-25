package docker

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type Client struct {
	socketPath string
	httpClient *http.Client
}

type FileEntry struct {
	Content []byte
	Mode    int64
}

type ContainerSpec struct {
	Name       string
	Hostname   string
	Image      string
	Cmd        []string
	Entrypoint []string
	Env        []string
	WorkDir    string
	Network    string
	VolumeName string
	Labels     map[string]string
	ShmSize    int64
	Memory     int64
	PidsLimit  int64
}

func New(socketPath string) *Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", socketPath)
		},
	}
	return &Client{
		socketPath: socketPath,
		httpClient: &http.Client{Transport: tr},
	}
}

func (c *Client) do(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://docker"+path, r)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return c.httpClient.Do(req)
}

func readError(resp *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return fmt.Errorf("docker %s %s: %d %s", resp.Request.Method, resp.Request.URL.Path, resp.StatusCode, strings.TrimSpace(string(b)))
}

func (c *Client) EnsureNetwork(ctx context.Context, name string) error {
	resp, err := c.do(ctx, http.MethodGet, "/networks/"+url.PathEscape(name), nil)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		return nil
	}
	payload := map[string]any{
		"Name":           name,
		"CheckDuplicate": true,
		"Driver":         "bridge",
	}
	resp, err = c.do(ctx, http.MethodPost, "/networks/create", payload)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode != http.StatusConflict {
		return readError(resp)
	}
	return nil
}

func (c *Client) CreateVolume(ctx context.Context, name string, labels map[string]string) error {
	resp, err := c.do(ctx, http.MethodPost, "/volumes/create", map[string]any{
		"Name":   name,
		"Labels": labels,
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return readError(resp)
	}
	return nil
}

func (c *Client) RemoveVolume(ctx context.Context, name string) error {
	resp, err := c.do(ctx, http.MethodDelete, "/volumes/"+url.PathEscape(name)+"?force=1", nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil
	}
	if resp.StatusCode >= 300 {
		return readError(resp)
	}
	return nil
}

func (c *Client) ImageExists(ctx context.Context, image string) (bool, error) {
	resp, err := c.do(ctx, http.MethodGet, "/images/"+url.PathEscape(image)+"/json", nil)
	if err != nil {
		return false, err
	}
	_ = resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		return true, nil
	}
	if resp.StatusCode == http.StatusNotFound {
		return false, nil
	}
	return false, readError(resp)
}

func (c *Client) PullImage(ctx context.Context, image string) error {
	resp, err := c.do(ctx, http.MethodPost, "/images/create?fromImage="+url.QueryEscape(image), nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return readError(resp)
	}
	_, err = io.Copy(io.Discard, resp.Body)
	return err
}

func (c *Client) CreateContainer(ctx context.Context, spec ContainerSpec) (string, error) {
	if spec.WorkDir == "" {
		spec.WorkDir = "/workspace"
	}
	shmSize := spec.ShmSize
	if shmSize == 0 {
		shmSize = 512 * 1024 * 1024
	}
	hostCfg := map[string]any{
		"Dns":           []string{"1.1.1.1", "9.9.9.9"},
		"DnsSearch":     []string{"."},
		"NetworkMode":   spec.Network,
		"Init":          true,
		"ShmSize":       shmSize,
		"Tmpfs":         map[string]string{"/run/agentbox": "rw,nosuid,size=16m"},
		"RestartPolicy": map[string]any{"Name": "unless-stopped"},
	}
	if spec.Memory > 0 {
		hostCfg["Memory"] = spec.Memory
	}
	if spec.PidsLimit > 0 {
		hostCfg["PidsLimit"] = spec.PidsLimit
	}
	if spec.VolumeName != "" {
		hostCfg["Binds"] = []string{spec.VolumeName + ":/workspace"}
	}
	cfg := map[string]any{
		"Hostname":   spec.Hostname,
		"Image":      spec.Image,
		"Env":        spec.Env,
		"WorkingDir": spec.WorkDir,
		"Labels":     spec.Labels,
		"HostConfig": hostCfg,
	}
	if len(spec.Cmd) > 0 {
		cfg["Cmd"] = spec.Cmd
	}
	if len(spec.Entrypoint) > 0 {
		cfg["Entrypoint"] = spec.Entrypoint
	}
	if spec.Network != "" {
		cfg["NetworkingConfig"] = map[string]any{
			"EndpointsConfig": map[string]any{
				spec.Network: map[string]any{},
			},
		}
	}
	path := "/containers/create"
	if spec.Name != "" {
		path += "?name=" + url.QueryEscape(spec.Name)
	}
	resp, err := c.do(ctx, http.MethodPost, path, cfg)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return "", readError(resp)
	}
	var out struct {
		ID string `json:"Id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", err
	}
	return out.ID, nil
}

func (c *Client) StartContainer(ctx context.Context, id string) error {
	resp, err := c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/start", nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified {
		return nil
	}
	if resp.StatusCode >= 300 {
		return readError(resp)
	}
	return nil
}

func (c *Client) StopContainer(ctx context.Context, id string, timeoutSec int) error {
	resp, err := c.do(ctx, http.MethodPost, fmt.Sprintf("/containers/%s/stop?t=%d", url.PathEscape(id), timeoutSec), nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified || resp.StatusCode == http.StatusNotFound {
		return nil
	}
	if resp.StatusCode >= 300 {
		return readError(resp)
	}
	return nil
}

func (c *Client) RemoveContainer(ctx context.Context, id string, force bool) error {
	f := "0"
	if force {
		f = "1"
	}
	resp, err := c.do(ctx, http.MethodDelete, "/containers/"+url.PathEscape(id)+"?force="+f, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil
	}
	if resp.StatusCode >= 300 {
		return readError(resp)
	}
	return nil
}

func (c *Client) ContainerRunning(ctx context.Context, id string) (bool, error) {
	if id == "" {
		return false, nil
	}
	resp, err := c.do(ctx, http.MethodGet, "/containers/"+url.PathEscape(id)+"/json", nil)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return false, nil
	}
	if resp.StatusCode >= 300 {
		return false, readError(resp)
	}
	var out struct {
		State struct {
			Running bool `json:"Running"`
		} `json:"State"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return false, err
	}
	return out.State.Running, nil
}

func buildTar(files map[string]FileEntry) (*bytes.Buffer, error) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	seenDirs := map[string]bool{}
	for path, entry := range files {
		clean := strings.TrimPrefix(path, "/")
		mode := entry.Mode
		if mode == 0 {
			mode = 0o600
		}
		parts := strings.Split(clean, "/")
		for i := 1; i < len(parts); i++ {
			dir := strings.Join(parts[:i], "/") + "/"
			if seenDirs[dir] {
				continue
			}
			seenDirs[dir] = true
			if err := tw.WriteHeader(&tar.Header{
				Name:     dir,
				Mode:     0o755,
				Typeflag: tar.TypeDir,
			}); err != nil {
				return nil, err
			}
		}
		hdr := &tar.Header{
			Name: clean,
			Mode: mode,
			Size: int64(len(entry.Content)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return nil, err
		}
		if _, err := tw.Write(entry.Content); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return &buf, nil
}

func (c *Client) CopyFiles(ctx context.Context, containerID string, files map[string]FileEntry) error {
	buf, err := buildTar(files)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, "http://docker/containers/"+url.PathEscape(containerID)+"/archive?path=/", buf)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-tar")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return readError(resp)
	}
	return nil
}

func (c *Client) WriteTmpfsFiles(ctx context.Context, containerID string, files map[string]FileEntry) error {
	buf, err := buildTar(files)
	if err != nil {
		return err
	}
	payload := map[string]any{
		"AttachStdin":  true,
		"AttachStdout": true,
		"AttachStderr": true,
		"Tty":          false,
		"Cmd":          []string{"tar", "-xf", "-", "-C", "/"},
	}
	resp, err := c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(containerID)+"/exec", payload)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return readError(resp)
	}
	var out struct {
		ID string `json:"Id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return err
	}
	conn, br, err := c.dialUpgradeExec(ctx, out.ID, false)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := io.Copy(conn, buf); err != nil {
		return err
	}
	if uc, ok := conn.(*net.UnixConn); ok {
		_ = uc.CloseWrite()
	}
	_, _ = io.Copy(io.Discard, br)
	code, err := c.execExitCode(ctx, out.ID)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("write tmpfs files exited %d", code)
	}
	return nil
}

func (c *Client) createExec(ctx context.Context, containerID string, cmd []string, workdir string, env []string, tty bool) (string, error) {
	payload := map[string]any{
		"AttachStdin":  tty,
		"AttachStdout": true,
		"AttachStderr": true,
		"Tty":          tty,
		"Cmd":          cmd,
	}
	if workdir != "" {
		payload["WorkingDir"] = workdir
	}
	if len(env) > 0 {
		payload["Env"] = env
	}
	resp, err := c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(containerID)+"/exec", payload)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return "", readError(resp)
	}
	var out struct {
		ID string `json:"Id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", err
	}
	return out.ID, nil
}

func (c *Client) dialUpgradeExec(ctx context.Context, execID string, tty bool) (net.Conn, *bufio.Reader, error) {
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	conn, err := dialer.DialContext(ctx, "unix", c.socketPath)
	if err != nil {
		return nil, nil, err
	}
	payload, err := json.Marshal(map[string]any{
		"Detach": false,
		"Tty":    tty,
	})
	if err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	reqStr := fmt.Sprintf("POST /exec/%s/start HTTP/1.1\r\nHost: docker\r\nContent-Type: application/json\r\nConnection: Upgrade\r\nUpgrade: tcp\r\nContent-Length: %d\r\n\r\n%s",
		url.PathEscape(execID), len(payload), payload)
	if _, err := conn.Write([]byte(reqStr)); err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodPost})
	if err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	if resp.StatusCode != http.StatusSwitchingProtocols && resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = conn.Close()
		return nil, nil, fmt.Errorf("docker exec start %s: %d %s", execID, resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return conn, br, nil
}

func (c *Client) execExitCode(ctx context.Context, execID string) (int, error) {
	resp, err := c.do(ctx, http.MethodGet, "/exec/"+url.PathEscape(execID)+"/json", nil)
	if err != nil {
		return -1, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return -1, readError(resp)
	}
	var out struct {
		ExitCode int `json:"ExitCode"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return -1, err
	}
	return out.ExitCode, nil
}

func (c *Client) ExecStream(ctx context.Context, containerID string, cmd []string, workdir string, env []string, onLine func(stream byte, line string)) (int, error) {
	execID, err := c.createExec(ctx, containerID, cmd, workdir, env, false)
	if err != nil {
		return -1, err
	}
	conn, br, err := c.dialUpgradeExec(ctx, execID, false)
	if err != nil {
		return -1, err
	}
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()
	defer conn.Close()

	var lineBuf [3]bytes.Buffer
	flush := func(stream byte, force bool) {
		if stream > 2 {
			return
		}
		b := &lineBuf[stream]
		for {
			data := b.Bytes()
			idx := bytes.IndexByte(data, '\n')
			if idx < 0 {
				break
			}
			line := strings.TrimSuffix(string(data[:idx]), "\r")
			b.Next(idx + 1)
			if onLine != nil {
				onLine(stream, line)
			}
		}
		if force && b.Len() > 0 {
			line := strings.TrimSuffix(b.String(), "\r")
			b.Reset()
			if onLine != nil {
				onLine(stream, line)
			}
		}
	}

	hdr := make([]byte, 8)
	for {
		_, err := io.ReadFull(br, hdr)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			if ctx.Err() != nil {
				return -1, ctx.Err()
			}
			return -1, err
		}
		stream := hdr[0]
		size := binary.BigEndian.Uint32(hdr[4:8])
		chunk := make([]byte, size)
		if _, err := io.ReadFull(br, chunk); err != nil {
			if ctx.Err() != nil {
				return -1, ctx.Err()
			}
			return -1, err
		}
		if stream <= 2 {
			lineBuf[stream].Write(chunk)
			flush(stream, false)
		}
	}
	flush(1, true)
	flush(2, true)
	return c.execExitCode(ctx, execID)
}

func (c *Client) ExecRun(ctx context.Context, containerID string, cmd []string, workdir string, env []string) (string, string, int, error) {
	var outBuf, errBuf strings.Builder
	code, err := c.ExecStream(ctx, containerID, cmd, workdir, env, func(stream byte, line string) {
		if stream == 2 {
			if errBuf.Len() > 0 {
				errBuf.WriteByte('\n')
			}
			errBuf.WriteString(line)
		} else {
			if outBuf.Len() > 0 {
				outBuf.WriteByte('\n')
			}
			outBuf.WriteString(line)
		}
	})
	return outBuf.String(), errBuf.String(), code, err
}

func (c *Client) ExecPTYStart(ctx context.Context, containerID string, cmd []string, workdir string, w, h int) (string, net.Conn, *bufio.Reader, error) {
	execID, err := c.createExec(ctx, containerID, cmd, workdir, nil, true)
	if err != nil {
		return "", nil, nil, err
	}
	conn, br, err := c.dialUpgradeExec(ctx, execID, true)
	if err != nil {
		return "", nil, nil, err
	}
	if w > 0 && h > 0 {
		_ = c.ExecResize(ctx, execID, w, h)
	}
	return execID, conn, br, nil
}

func (c *Client) ExecResize(ctx context.Context, execID string, w, h int) error {
	path := "/exec/" + url.PathEscape(execID) + "/resize?h=" + strconv.Itoa(h) + "&w=" + strconv.Itoa(w)
	resp, err := c.do(ctx, http.MethodPost, path, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return readError(resp)
	}
	return nil
}
