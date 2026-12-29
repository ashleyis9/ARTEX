package serverstatus

// config.go 服务器状态（Glances / vnstat）多服务器配置：
//   enhanced/config/server_status.yaml  ← 已登记服务器列表（本机 + 新机部署时自动 register 写入）
//   enabled: true
//   servers:
//     - id: tigga-vps
//       name: "Tigga 主 VPS"
//       glances: "http://127.0.0.1:61208"
//       auth: { username: tigga, password_file: "/root/.config/glances/tigga.pwd" }
//       vnstat: local          # local = 同机执行 `vnstat --json`（无 vnstat 则 traffic 为空）
// 不写死哪台服务器：新服务器部署 Tigga 时 install 脚本自动 POST /api/enhanced/server-status/register 登记。

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// Auth Glances Basic Auth 凭据（只在后端使用，不下发前端）。
type Auth struct {
	Username     string `yaml:"username" json:"username"`
	Password     string `yaml:"password,omitempty" json:"-"`
	PasswordFile string `yaml:"password_file,omitempty" json:"-"`
}

// Server 一台被登记的服务器。
type Server struct {
	ID      string   `yaml:"id" json:"id"`
	Name    string   `yaml:"name" json:"name"`
	Glances string   `yaml:"glances" json:"glances"`
	Auth    Auth     `yaml:"auth,omitempty" json:"auth,omitempty"`
	Vnstat  string   `yaml:"vnstat,omitempty" json:"vnstat,omitempty"` // local（默认）| "" 关闭
	Tags    []string `yaml:"tags,omitempty" json:"tags,omitempty"`
}

// Config server_status.yaml 结构。
type Config struct {
	Enabled bool     `yaml:"enabled" json:"enabled"`
	Servers []Server `yaml:"servers" json:"servers"`
}

func trimSpace(s string) string { return strings.TrimSpace(s) }

// Path 配置文件位置：<baseDir>/enhanced/config/server_status.yaml
func Path(baseDir string) string {
	return filepath.Join(baseDir, "enhanced", "config", "server_status.yaml")
}

// Load 读取配置；文件不存在返回 enabled=false 的空配置、found=false、nil 错误。
func Load(baseDir string) (*Config, bool, error) {
	cfg := &Config{}
	path := Path(baseDir)
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, false, nil
		}
		return cfg, false, fmt.Errorf("读取 server_status.yaml 失败: %w", err)
	}
	if err := yaml.Unmarshal(b, cfg); err != nil {
		return cfg, true, fmt.Errorf("解析 server_status.yaml 失败: %w", err)
	}
	normalize(cfg)
	return cfg, true, nil
}

func normalize(cfg *Config) {
	seen := map[string]bool{}
	out := cfg.Servers[:0]
	for _, s := range cfg.Servers {
		s.ID = trimSpace(s.ID)
		s.Name = trimSpace(s.Name)
		s.Glances = strings.TrimRight(trimSpace(s.Glances), "/")
		s.Auth.Username = trimSpace(s.Auth.Username)
		s.Auth.PasswordFile = trimSpace(s.Auth.PasswordFile)
		s.Vnstat = strings.ToLower(trimSpace(s.Vnstat))
		if s.ID == "" || seen[s.ID] {
			continue
		}
		if s.Name == "" {
			s.Name = s.ID
		}
		if s.Vnstat == "" {
			s.Vnstat = "local"
		}
		seen[s.ID] = true
		out = append(out, s)
	}
	cfg.Servers = out
}

// Save 写回配置（原子：临时文件 + rename；0600——含凭据/密码文件路径）。
func Save(baseDir string, cfg *Config) error {
	normalize(cfg)
	path := Path(baseDir)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := yaml.Marshal(cfg)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Find 按 id 查服务器。
func (c *Config) Find(id string) (Server, bool) {
	if c == nil {
		return Server{}, false
	}
	for _, s := range c.Servers {
		if s.ID == id {
			return s, true
		}
	}
	return Server{}, false
}

// Upsert 新增或更新（同 id 覆盖），返回是否为新增。
func (c *Config) Upsert(s Server) bool {
	for i := range c.Servers {
		if c.Servers[i].ID == s.ID {
			// 保留旧密码文件/密码（若新条目没带）
			if s.Auth.Password == "" && s.Auth.PasswordFile == "" {
				s.Auth = c.Servers[i].Auth
			}
			c.Servers[i] = s
			return false
		}
	}
	c.Servers = append(c.Servers, s)
	return true
}

// Delete 按 id 删除。
func (c *Config) Delete(id string) bool {
	for i := range c.Servers {
		if c.Servers[i].ID == id {
			c.Servers = append(c.Servers[:i], c.Servers[i+1:]...)
			return true
		}
	}
	return false
}

// Password 取 Basic Auth 密码：优先 PasswordFile，其次明文 Password。
func (s Server) Password() (string, error) {
	if s.Auth.PasswordFile != "" {
		b, err := os.ReadFile(s.Auth.PasswordFile)
		if err != nil {
			return "", fmt.Errorf("读取密码文件失败: %w", err)
		}
		return strings.TrimSpace(string(b)), nil
	}
	return s.Auth.Password, nil
}
