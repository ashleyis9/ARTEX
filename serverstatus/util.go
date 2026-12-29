package serverstatus

import (
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strings"
)

var idRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

func jsonUnmarshal(b []byte, v interface{}) error { return json.Unmarshal(b, v) }

// validateServer 校验 id/地址（只允许 http/https；防 SSRF 的地址来自配置本身，限 scheme）。
func validateServer(s Server) error {
	if !idRe.MatchString(strings.ToLower(s.ID)) {
		return errors.New("id 需为小写字母/数字/-/_，1~64 位")
	}
	if strings.TrimSpace(s.Glances) == "" {
		return errors.New("glances 地址不能为空")
	}
	u, err := url.Parse(s.Glances)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("glances 地址需为 http(s)://host:port")
	}
	return nil
}
