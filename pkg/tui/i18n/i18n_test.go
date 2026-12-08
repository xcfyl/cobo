package i18n

import "testing"

func TestBundleLookupPlaceholderAndFallback(t *testing.T) {
	if got := EnUS.T(KeyCopiedToast, "count", 42, "method", "pbcopy"); got != "Copied 42 chars · pbcopy" {
		t.Fatalf("EnUS format mismatch: %q", got)
	}
	if got := ZhCN.T(KeyNewOutput, "count", 7); got != " ↓ 新输出 +7 · End " {
		t.Fatalf("ZhCN format mismatch: %q", got)
	}
	custom := Extend(ZhCN, "zh-custom", map[Key]string{KeySave: "立即保存"})
	if custom.T(KeySave) != "立即保存" {
		t.Fatalf("override failed: %q", custom.T(KeySave))
	}
	if custom.T(KeyCancel) != "取消" {
		t.Fatalf("fallback to ZhCN failed: %q", custom.T(KeyCancel))
	}
	var zero Bundle
	if zero.T(KeyOK) != "OK" {
		t.Fatalf("zero bundle should fallback to EnUS, got %q", zero.T(KeyOK))
	}
	if EnUS.T("missing.key") != "missing.key" {
		t.Fatal("unknown key should echo itself")
	}
}
