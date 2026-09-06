package internal

import (
	"fmt"
	"os"

	"gopkg.in/yaml.v3"
)

// LoadConfig 读取并解析给定路径的 YAML 配置。
func LoadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	config := DefaultConfig()
	if err := yaml.Unmarshal(data, config); err != nil {
		return nil, err
	}
	return config, nil
}

// Check 校验 hub 模式下 hub 平台已配置且已启用。
func (c *Config) Check() error {
	if pc, ok := c.Platforms[c.Hub]; c.Mode == "hub" && (!ok || !pc.Enabled) {
		return fmt.Errorf("Hub Platform Not Configured: %s", c.Hub)
	}
	return nil
}

// SaveConfig 将配置序列化为 YAML 并写入给定路径。
func SaveConfig(path string, config *Config) error {
	data, err := yaml.Marshal(config)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0644)
}

// DefaultConfig 构建内置配置，为每个受支持的平台各生成一条配置项。
func DefaultConfig() *Config {
	return &Config{
		LogLevel:  "info",
		Mode:      "hub",
		Hub:       "matrix",
		RetentDay: 7,
		Platforms: map[string]PlatformConfig{
			"onebot": {
				Driver: "onebot", Enabled: true,
				Config: Properties{
					"address":      "ws://localhost:3001",
					"access_token": "",
					"hub_chat":     "",
					"listen":       "",
				},
			},
			"milky": {
				Driver: "milky", Enabled: false,
				Config: Properties{
					"api_url":         "http://localhost:3000",
					"access_token":    "",
					"event_transport": "websocket",
					"listen":          "",
					"hub_chat":        "",
				},
			},
			"matrix": {
				Driver: "matrix", Enabled: true,
				Config: Properties{
					"api_url": "http://localhost:8448",
					"domain":  "localhost",
					"appservice": Properties{
						"id":        "relify",
						"token":     "relify",
						"namespace": "relify_",
						"listen":    "http://localhost:6168",
					},
				},
			},
			"telegram": {
				Driver: "telegram", Enabled: false,
				Config: Properties{
					"token":        "",
					"api_url":      "https://api.telegram.org",
					"poll_timeout": 30,
					"hub_chat":     "",
				},
			},
			"kook": {
				Driver: "kook", Enabled: false,
				Config: Properties{
					"token":       "",
					"api_url":     "https://www.kookapp.cn/api/v3",
					"hub_chat":    "",
					"ignore_bots": true,
				},
			},
			"discord": {
				Driver: "discord", Enabled: false,
				Config: Properties{
					"token":       "",
					"api_url":     "https://discord.com/api",
					"hub_chat":    "",
					"ignore_bots": true,
				},
			},
			"qq": {
				Driver: "qq", Enabled: false,
				Config: Properties{
					"app_id":        "",
					"app_secret":    "",
					"api_url":       "https://api.sgroup.qq.com",
					"hub_chat":      "",
					"hub_chat_type": "group",
				},
			},
		},
	}
}
