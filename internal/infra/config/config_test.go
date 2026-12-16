package config

import (
	"os"
	"testing"
)

func TestLoadConfig_EnvOverlay(t *testing.T) {
	os.Setenv("MYSQL_PASSWORD", "env_secret_password")
	defer os.Unsetenv("MYSQL_PASSWORD")

	conf, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}

	if conf.MysqlConfig.Password != "env_secret_password" {
		t.Errorf("Expected MYSQL_PASSWORD to be 'env_secret_password', got '%s'", conf.MysqlConfig.Password)
	}
}

func TestLoadConfig_EnvDBOverlay(t *testing.T) {
	os.Setenv("MYSQL_USER", "svc_message")
	os.Setenv("DB_NAME", "chat_message")
	defer os.Unsetenv("MYSQL_USER")
	defer os.Unsetenv("DB_NAME")

	conf, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}
	if conf.MysqlConfig.User != "svc_message" {
		t.Errorf("expected MYSQL_USER overlay, got %q", conf.MysqlConfig.User)
	}
	if conf.MysqlConfig.DatabaseName != "chat_message" {
		t.Errorf("expected DB_NAME overlay, got %q", conf.MysqlConfig.DatabaseName)
	}
}

func TestGetConfig_Singleton(t *testing.T) {
	c1 := GetConfig()
	c2 := GetConfig()

	if c1 != c2 {
		t.Error("GetConfig should return the same instance (singleton)")
	}
}

func TestLoadConfig_MultiPodEnvOverlay(t *testing.T) {
	t.Run("POD_IP synthesizes GrpcAddr with configured or overridden port", func(t *testing.T) {
		t.Setenv("POD_IP", "10.42.1.25")
		t.Setenv("CONNECTOR_GRPC_PORT", "8011")
		t.Setenv("CONNECTOR_GRPC_ADDR", "")

		conf, err := LoadConfig()
		if err != nil {
			t.Fatalf("LoadConfig failed: %v", err)
		}
		if conf.MainConfig.GrpcAddr != "10.42.1.25:8011" {
			t.Errorf("expected GrpcAddr 10.42.1.25:8011, got %q", conf.MainConfig.GrpcAddr)
		}
	})

	t.Run("explicit CONNECTOR_GRPC_ADDR overrides POD_IP and expands placeholder", func(t *testing.T) {
		t.Setenv("POD_IP", "10.42.2.9")
		t.Setenv("CONNECTOR_GRPC_ADDR", "$(POD_IP):9001")

		conf, err := LoadConfig()
		if err != nil {
			t.Fatalf("LoadConfig failed: %v", err)
		}
		if conf.MainConfig.GrpcAddr != "10.42.2.9:9001" {
			t.Errorf("expected expanded GrpcAddr 10.42.2.9:9001, got %q", conf.MainConfig.GrpcAddr)
		}

		t.Setenv("CONNECTOR_GRPC_ADDR", "connector-0.connector:8001")
		conf, err = LoadConfig()
		if err != nil {
			t.Fatalf("LoadConfig failed: %v", err)
		}
		if conf.MainConfig.GrpcAddr != "connector-0.connector:8001" {
			t.Errorf("expected explicit GrpcAddr, got %q", conf.MainConfig.GrpcAddr)
		}
	})

	t.Run("SNOWFLAKE_MACHINE_ID validates 0..1023 bounds", func(t *testing.T) {
		t.Setenv("SNOWFLAKE_MACHINE_ID", "42")
		conf, err := LoadConfig()
		if err != nil {
			t.Fatalf("LoadConfig failed: %v", err)
		}
		if conf.SnowflakeConfig.MachineID != 42 {
			t.Errorf("expected MachineID 42, got %d", conf.SnowflakeConfig.MachineID)
		}

		t.Setenv("SNOWFLAKE_MACHINE_ID", "2048")
		conf, err = LoadConfig()
		if err != nil {
			t.Fatalf("LoadConfig failed: %v", err)
		}
		if conf.SnowflakeConfig.MachineID == 2048 {
			t.Errorf("expected out-of-range SNOWFLAKE_MACHINE_ID to be ignored")
		}
	})
}
