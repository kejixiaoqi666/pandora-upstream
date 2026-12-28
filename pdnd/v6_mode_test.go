package main

import (
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/aegispanel/nodeagent/panel"
	"github.com/aegispanel/nodeagent/v6core"
)

func TestV6SessionFeaturesExact(t *testing.T) {
	want := []string{panel.FeatureUsersDelta, panel.FeatureCertACME, panel.FeatureHy2Hop, panel.FeatureProtoHY3, panel.FeatureProtoFless, panel.FeatureProtoFraw, panel.FeatureListenIP}
	if got := v6SessionFeatures(); !slices.Equal(got, want) {
		t.Fatalf("features=%v", got)
	}
	for _, unsupported := range []string{panel.FeatureDefense, panel.FeatureFrawMedia, panel.FeatureBandwidthLimit, panel.FeatureConnLimit, panel.FeatureSniff, panel.FeatureRuleSets, panel.FeatureOutboundGroup, panel.FeatureUpgrade} {
		if slices.Contains(v6SessionFeatures(), unsupported) {
			t.Fatalf("unsupported feature advertised: %s", unsupported)
		}
	}
}

func TestV6WorkersConfigAndOptions(t *testing.T) {
	writeCfg := func(body string) string {
		path := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}

	// 合法配置值校验
	for _, body := range []string{
		`{"panel":{"address":"panel.example.test:9443"}}`,
		`{"panel":{"address":"panel.example.test:9443"},"v6_workers":"auto","v6_pin_workers":true}`,
		`{"panel":{"address":"panel.example.test:9443"},"v6_workers":"1","v6_pin_workers":false}`,
		`{"panel":{"address":"panel.example.test:9443"},"v6_workers":"4"}`,
		`{"panel":{"address":"panel.example.test:9443"},"v6_workers":"64"}`,
	} {
		if _, err := loadConfig(writeCfg(body)); err != nil {
			t.Fatalf("valid config rejected (%s): %v", body, err)
		}
	}

	// 非法配置值必须拒绝
	for _, body := range []string{
		`{"panel":{"address":"panel.example.test:9443"},"v6_workers":"0"}`,
		`{"panel":{"address":"panel.example.test:9443"},"v6_workers":"65"}`,
		`{"panel":{"address":"panel.example.test:9443"},"v6_workers":"bad"}`,
	} {
		if _, err := loadConfig(writeCfg(body)); err == nil {
			t.Fatalf("invalid config accepted: %s", body)
		}
	}

	// buildV6EngineOptions 优先级：CLI > ENV > config
	log := slog.New(slog.DiscardHandler)
	bTrue, bFalse := true, false
	cfg := &config{V6Workers: "4", V6PinWorkers: &bFalse}

	t.Run("default_empty", func(t *testing.T) {
		t.Setenv(v6core.EnvV6Workers, "")
		t.Setenv(v6core.EnvV6PinWorkers, "")
		opts, err := buildV6EngineOptions(&config{}, "/bin/rn_server_bin", log, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		if opts.Workers != "" || opts.PinWorkersSet {
			t.Fatalf("unexpected default opts: %+v", opts)
		}
	})
	t.Run("config_only", func(t *testing.T) {
		t.Setenv(v6core.EnvV6Workers, "")
		t.Setenv(v6core.EnvV6PinWorkers, "")
		opts, err := buildV6EngineOptions(cfg, "/bin/rn_server_bin", log, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		if opts.Workers != "4" || !opts.PinWorkersSet || opts.PinWorkers {
			t.Fatalf("unexpected config opts: %+v", opts)
		}
	})
	t.Run("env_overrides_config", func(t *testing.T) {
		t.Setenv(v6core.EnvV6Workers, "auto")
		t.Setenv(v6core.EnvV6PinWorkers, "true")
		opts, err := buildV6EngineOptions(cfg, "/bin/rn_server_bin", log, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		if opts.Workers != "auto" || !opts.PinWorkersSet || !opts.PinWorkers {
			t.Fatalf("unexpected env opts: %+v", opts)
		}
	})
	t.Run("cli_overrides_env_and_config", func(t *testing.T) {
		t.Setenv(v6core.EnvV6Workers, "auto")
		t.Setenv(v6core.EnvV6PinWorkers, "true")
		opts, err := buildV6EngineOptions(&config{V6Workers: "2", V6PinWorkers: &bTrue}, "/bin/rn_server_bin", log, "3", &bFalse)
		if err != nil {
			t.Fatal(err)
		}
		if opts.Workers != "3" || !opts.PinWorkersSet || opts.PinWorkers {
			t.Fatalf("unexpected cli opts: %+v", opts)
		}
	})
	t.Run("invalid_env_rejected", func(t *testing.T) {
		t.Setenv(v6core.EnvV6Workers, "65")
		t.Setenv(v6core.EnvV6PinWorkers, "")
		if _, err := buildV6EngineOptions(cfg, "/bin/rn_server_bin", log, "", nil); err == nil {
			t.Fatal("expected invalid env workers error")
		}
	})
}
