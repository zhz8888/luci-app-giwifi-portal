package config

import "testing"

// TestConfigLookupEdges 验证 nil 配置、缺失段与正常段查找。
func TestConfigLookupEdges(t *testing.T) {
	var nilConfig *Config
	if got := nilConfig.Lookup("missing"); got != nil {
		t.Fatalf("nil Config.Lookup = %#v，期望 nil", got)
	}
	cfg := &Config{Sections: map[string]*Section{"main": {Name: "main", Type: "giwifi"}}}
	if got := cfg.Lookup("missing"); got != nil {
		t.Fatalf("缺失段 Lookup = %#v，期望 nil", got)
	}
	if got := cfg.Lookup("main"); got == nil || got.Name != "main" {
		t.Fatalf("已有段 Lookup = %#v", got)
	}
}

// TestConfigEnsureInitializesDefensiveFields 验证 ensure 对零值、nil 段与缺失 Options 的修复。
func TestConfigEnsureInitializesDefensiveFields(t *testing.T) {
	cfg := &Config{}
	first := cfg.ensure("main", "giwifi")
	if first == nil || first.Name != "main" || first.Type != "giwifi" || first.Options == nil {
		t.Fatalf("首次 ensure 结果错误: %#v", first)
	}
	if len(cfg.Order) != 1 || cfg.Order[0] != "main" {
		t.Fatalf("Order = %v，期望 [main]", cfg.Order)
	}

	// 已存在段只更新类型，不重复追加顺序。
	first.Options["base_url"] = "http://example.test"
	again := cfg.ensure("main", "account")
	if again != first || again.Type != "account" || again.Options["base_url"] == "" {
		t.Fatalf("重复 ensure 应复用段并保留选项: %#v", again)
	}
	if len(cfg.Order) != 1 {
		t.Fatalf("重复 ensure 不应追加 Order: %v", cfg.Order)
	}

	// 防御性分支：Sections 中有 nil 或缺少 Options 的段。
	cfg.Sections["nil-section"] = nil
	cfg.Sections["empty-section"] = &Section{Name: "empty-section", Type: "giwifi"}
	fromNil := cfg.ensure("nil-section", "account")
	if fromNil == nil || fromNil.Name != "nil-section" || fromNil.Type != "account" || fromNil.Options == nil {
		t.Fatalf("nil 段 ensure 结果错误: %#v", fromNil)
	}
	empty := cfg.ensure("empty-section", "global")
	if empty.Type != "global" || empty.Options == nil {
		t.Fatalf("缺失 Options 的段未被初始化: %#v", empty)
	}
}
