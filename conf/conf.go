package conf

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/spf13/viper"
)

const DefaultNodeRetryCount = 1
const DefaultNodeTimeout = 15

type Conf struct {
	LogConfig   LogConfig    `mapstructure:"Log"`
	NodeConfigs []NodeConfig `mapstructure:"Nodes"`
	PprofPort   int          `mapstructure:"PprofPort"`
}

type LogConfig struct {
	Level  string `mapstructure:"Level"`
	Output string `mapstructure:"Output"`
	Access string `mapstructure:"Access"`
}

type NodeConfig struct {
	APIHost              string `mapstructure:"ApiHost"`
	NodeID               int    `mapstructure:"NodeID"`
	Key                  string `mapstructure:"ApiKey"`
	Timeout              int    `mapstructure:"Timeout"`
	RetryCount           *int   `mapstructure:"RetryCount"`
	AnyTLSRejectHTTP     *bool  `mapstructure:"AnyTLSRejectHTTP"`
	AnyTLSMaxPendingAuth uint32 `mapstructure:"AnyTLSMaxPendingAuth"`
	TrafficCacheDir      string `mapstructure:"TrafficCacheDir"`
}

func New() *Conf {
	return &Conf{
		LogConfig: LogConfig{
			Level:  "info",
			Output: "",
			Access: "none",
		},
	}
}

func (p *Conf) LoadFromPath(filePath string) error {
	f, err := os.Open(filePath)
	if err != nil {
		return fmt.Errorf("open config file error: %s", err)
	}
	defer f.Close()
	v := viper.New()
	v.SetConfigFile(filePath)
	if err := v.ReadInConfig(); err != nil {
		return fmt.Errorf("read config file error: %s", err)
	}
	if err := v.Unmarshal(p); err != nil {
		return fmt.Errorf("unmarshal config error: %s", err)
	}
	for i := range p.NodeConfigs {
		if p.NodeConfigs[i].RetryCount == nil {
			p.NodeConfigs[i].RetryCount = intPtr(DefaultNodeRetryCount)
		}
		if p.NodeConfigs[i].TrafficCacheDir == "" {
			if runtime.GOOS == "linux" {
				p.NodeConfigs[i].TrafficCacheDir = "/var/lib/v2node/traffic"
			} else {
				base, err := os.UserCacheDir()
				if err != nil {
					return fmt.Errorf("traffic cache directory: %w", err)
				}
				p.NodeConfigs[i].TrafficCacheDir = filepath.Join(base, "v2node", "traffic")
			}
		}
	}
	return nil
}

func intPtr(v int) *int {
	return &v
}
