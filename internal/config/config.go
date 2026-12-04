package config

import (
	"os"
	"path/filepath"

	"github.com/spf13/viper"
)

// Config stores all application configuration
type Config struct {
	Environment         string `mapstructure:"ENVIRONMENT"`
	Port                string `mapstructure:"PORT"`
	DBUrl               string `mapstructure:"DATABASE_URL"`
	DBUrlUnpooled       string `mapstructure:"DATABASE_URL_UNPOOLED"`
	RedisURL            string `mapstructure:"REDIS_URL"`
	JWTSecret           string `mapstructure:"JWT_SECRET"`
	NeonBranch          string `mapstructure:"NEON_BRANCH"`
	NeonRealtimeURL     string `mapstructure:"NEON_REALTIME_URL"`
	NeonRealtimeSecret  string `mapstructure:"NEON_REALTIME_SECRET"`
	RealtimeSignerURL   string `mapstructure:"REALTIME_SIGNER_URL"`
	AWSAccessKeyID      string `mapstructure:"AWS_ACCESS_KEY_ID"`
	AWSSecretAccessKey  string `mapstructure:"AWS_SECRET_ACCESS_KEY"`
	AWSEndpointURLS3    string `mapstructure:"AWS_ENDPOINT_URL_S3"`
	AWSRegion           string `mapstructure:"AWS_REGION"`
	ObjectStorageBucket string `mapstructure:"OBJECT_STORAGE_BUCKET"`
}

// LoadConfig reads configuration from .env (or .env.local fallback) and environment variables.
func LoadConfig(path string) (config Config, err error) {
	v := viper.New()
	v.SetConfigType("env")

	envFile := filepath.Join(path, ".env")
	if _, statErr := os.Stat(envFile); statErr == nil {
		v.SetConfigFile(envFile)
	} else {
		envLocalFile := filepath.Join(path, ".env.local")
		if _, localErr := os.Stat(envLocalFile); localErr == nil {
			v.SetConfigFile(envLocalFile)
		}
	}

	v.AutomaticEnv() // Override with environment variables if set

	if v.ConfigFileUsed() != "" {
		if err = v.ReadInConfig(); err != nil {
			return
		}
	}

	keys := []string{
		"ENVIRONMENT",
		"PORT",
		"DATABASE_URL",
		"DATABASE_URL_UNPOOLED",
		"REDIS_URL",
		"JWT_SECRET",
		"NEON_BRANCH",
		"NEON_REALTIME_URL",
		"NEON_REALTIME_SECRET",
		"REALTIME_SIGNER_URL",
		"AWS_ACCESS_KEY_ID",
		"AWS_SECRET_ACCESS_KEY",
		"AWS_ENDPOINT_URL_S3",
		"AWS_REGION",
		"OBJECT_STORAGE_BUCKET",
	}
	for _, key := range keys {
		_ = v.BindEnv(key)
	}

	err = v.Unmarshal(&config)
	return
}
