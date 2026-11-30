package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

func dataIdentity(data string) string {
	path, _ := filepath.Abs(data)
	path = filepath.Clean(path)
	if runtime.GOOS == "windows" {
		path = strings.ToLower(path)
	}
	sum := sha256.Sum256([]byte(path))
	return hex.EncodeToString(sum[:])
}
func localAddress(raw string) (string, bool) {
	u, e := url.Parse(strings.TrimSpace(raw))
	if e != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" {
		return "", false
	}
	port, e := strconv.Atoi(u.Port())
	return u.String(), e == nil && port > 0 && port <= 65535
}
func activateExisting(data string) bool {
	client := &http.Client{Timeout: 500 * time.Millisecond, Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("redirect disabled") }}
	for attempt := 0; attempt < 6; attempt++ {
		raw, e := os.ReadFile(filepath.Join(data, "address"))
		base, ok := localAddress(string(raw))
		if e == nil && ok {
			response, e := client.Get(base + "/api/desktop/identity")
			if e == nil {
				var identity struct {
					App     string `json:"app"`
					Data    string `json:"data"`
					Desktop bool   `json:"desktop"`
				}
				e = json.NewDecoder(http.MaxBytesReader(nil, response.Body, 4096)).Decode(&identity)
				response.Body.Close()
				if e == nil && response.StatusCode == 200 && identity.App == "GameTrail" && identity.Data == dataIdentity(data) && identity.Desktop {
					request, _ := http.NewRequest("POST", base+"/api/desktop/activate", bytes.NewReader(nil))
					request.Header.Set("Origin", base)
					response, e = client.Do(request)
					if e == nil {
						response.Body.Close()
						if response.StatusCode == 204 {
							return true
						}
					}
				}
			}
		}
		if attempt < 5 {
			time.Sleep(100 * time.Millisecond)
		}
	}
	return false
}
