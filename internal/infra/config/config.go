package config

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/BurntSushi/toml"
)

type MainConfig struct {
	AppName  string `toml:"appName"`
	Host     string `toml:"host"`
	Port     int    `toml:"port"`
	GrpcPort int    `toml:"grpcPort"`
	GrpcAddr string `toml:"grpcAddr"`
}

type MysqlConfig struct {
	Host         string `toml:"host"`
	Port         int    `toml:"port"`
	User         string `toml:"user"`
	Password     string `toml:"password"`
	DatabaseName string `toml:"databaseName"`
}

type RedisConfig struct {
	Host     string `toml:"host"`
	Port     int    `toml:"port"`
	Password string `toml:"password"`
	Db       int    `toml:"db"`
}

type KafkaConfig struct {
	HostPort string        `toml:"hostPort"`
	Timeout  time.Duration `toml:"timeout"`
}

type StaticSrcConfig struct {
	StaticAvatarPath string `toml:"staticAvatarPath"`
	StaticFilePath   string `toml:"staticFilePath"`
}

type JWTConfig struct {
	Secret             string `toml:"secret"`
	AccessTokenExpiry  int    `toml:"accessTokenExpiry"`
	RefreshTokenExpiry int    `toml:"refreshTokenExpiry"`
}

type SnowflakeConfig struct {
	MachineID int64 `toml:"machineId"`
}

type Config struct {
	MainConfig      `toml:"mainConfig"`
	MysqlConfig     `toml:"mysqlConfig"`
	RedisConfig     `toml:"redisConfig"`
	KafkaConfig     `toml:"kafkaConfig"`
	StaticSrcConfig `toml:"staticSrcConfig"`
	JWTConfig       `toml:"jwtConfig"`
	SnowflakeConfig `toml:"snowflakeConfig"`
}

var (
	configInstance *Config
	once           sync.Once
)

func LoadConfig() (*Config, error) {
	newConfig := new(Config)
	execPath, _ := os.Executable()
	execDir := filepath.Dir(execPath)

	paths := []string{
		"configs/config_local.toml",
		"configs/config.toml",
		filepath.Join(execDir, "configs/config_local.toml"),
		filepath.Join(execDir, "configs/config.toml"),
		"/app/configs/config.toml",
		"/app/config.toml",
		"../../configs/config_local.toml",
		"../../configs/config.toml",
		"../../../configs/config_local.toml",
		"../../../configs/config.toml",
		"../../../../configs/config_local.toml",
		"../../../../configs/config.toml",
		"../../../../../configs/config_local.toml",
		"../../../../../configs/config.toml",
	}

	found := false
	for _, path := range paths {
		if _, err := os.Stat(path); err == nil {
			if _, err := toml.DecodeFile(path, newConfig); err == nil {
				found = true
				break
			}
		}
	}

	if !found {
		return nil, fmt.Errorf("could not find or decode configuration file in any of the search paths")
	}

	overlayEnvVars(newConfig)

	return newConfig, nil
}

func overlayEnvVars(c *Config) {
	if v := os.Getenv("MYSQL_HOST"); v != "" {
		c.MysqlConfig.Host = v
	}
	if v := os.Getenv("MYSQL_PORT"); v != "" {
		if port, err := strconv.Atoi(v); err == nil {
			c.MysqlConfig.Port = port
		}
	}
	if v := os.Getenv("MYSQL_USER"); v != "" {
		c.MysqlConfig.User = v
	}
	if v := os.Getenv("DB_NAME"); v != "" {
		c.MysqlConfig.DatabaseName = v
	}
	if v := os.Getenv("MYSQL_PASSWORD"); v != "" {
		c.MysqlConfig.Password = v
	}

	if v := os.Getenv("REDIS_HOST"); v != "" {
		c.RedisConfig.Host = v
	}
	if v := os.Getenv("REDIS_PORT"); v != "" {
		if port, err := strconv.Atoi(v); err == nil {
			c.RedisConfig.Port = port
		}
	}
	if v := os.Getenv("REDIS_PASSWORD"); v != "" {
		c.RedisConfig.Password = v
	}
	if v := os.Getenv("JWT_SECRET"); v != "" {
		c.JWTConfig.Secret = v
	}
	if v := os.Getenv("KAFKA_HOST_PORT"); v != "" {
		c.KafkaConfig.HostPort = v
	}

	if v := os.Getenv("CONNECTOR_GRPC_PORT"); v != "" {
		if port, err := strconv.Atoi(v); err == nil {
			c.MainConfig.GrpcPort = port
		}
	}
	podIP := strings.TrimSpace(os.Getenv("POD_IP"))
	if v := strings.TrimSpace(os.Getenv("CONNECTOR_GRPC_ADDR")); v != "" {
		if podIP != "" && strings.Contains(v, "$(POD_IP)") {
			v = strings.ReplaceAll(v, "$(POD_IP)", podIP)
		}
		if !strings.Contains(v, "$(") {
			c.MainConfig.GrpcAddr = v
		}
	} else if podIP != "" {
		port := c.MainConfig.GrpcPort
		if port <= 0 {
			port = 8001
		}
		c.MainConfig.GrpcAddr = net.JoinHostPort(podIP, strconv.Itoa(port))
	}
	if v := strings.TrimSpace(os.Getenv("SNOWFLAKE_MACHINE_ID")); v != "" {
		if id, err := strconv.ParseInt(v, 10, 64); err == nil && id >= 0 && id <= 1023 {
			c.SnowflakeConfig.MachineID = id
		}
	}
}

func GetConfig() *Config {
	once.Do(func() {
		var err error
		configInstance, err = LoadConfig()
		if err != nil {
			panic(fmt.Sprintf("Failed to load configuration: %v", err))
		}
	})
	return configInstance
}
