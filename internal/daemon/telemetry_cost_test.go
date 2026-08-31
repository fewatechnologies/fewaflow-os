package daemon

import (
	"math"
	"testing"
	"time"
)

// A verbatim assistant record from a real transcript. It is the shape the
// pricing path has to get right: cache reads are 99% of the tokens but the
// cheapest class, so anything that prices the token *total* lands nowhere near.
const realLine = `{"timestamp":"2026-07-17T09:21:00.000Z","message":{"model":"claude-opus-4-8","usage":{"input_tokens":2,"cache_creation_input_tokens":2896,"cache_read_input_tokens":316633,"output_tokens":170,"cache_creation":{"ephemeral_1h_input_tokens":2896,"ephemeral_5m_input_tokens":0}}}}`

func closeTo(t *testing.T, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-9 {
		t.Fatalf("got %.10f, want %.10f", got, want)
	}
}

func TestLineUsageSplitsClasses(t *testing.T) {
	day, model, u, ok := lineUsage(realLine)
	if !ok {
		t.Fatal("expected a usage line")
	}
	if day != "2026-07-17" || model != "claude-opus-4-8" {
		t.Fatalf("got day=%q model=%q", day, model)
	}
	want := usage{In: 2, Out: 170, Read: 316633, W5m: 0, W1h: 2896}
	if u != want {
		t.Fatalf("got %+v, want %+v", u, want)
	}
	if u.total() != 319701 {
		t.Fatalf("total = %d, want 319701", u.total())
	}
}

func TestPriceUSDPerClass(t *testing.T) {
	_, _, u, _ := lineUsage(realLine)
	// (2*5 + 170*25 + 316633*0.50 + 2896*10) / 1e6 = 191536.5 / 1e6
	closeTo(t, priceUSD("claude-opus-4-8", u), 0.1915365)
}

// The 1-hour cache write costs 2x input and the 5-minute write 1.25x. Billing
// both at one blended rate would misprice a 1h-heavy session by ~60%.
func TestCacheWriteTTLPricedApart(t *testing.T) {
	closeTo(t, priceUSD("claude-opus-4-8", usage{W1h: 1_000_000}), 10)
	closeTo(t, priceUSD("claude-opus-4-8", usage{W5m: 1_000_000}), 6.25)
	closeTo(t, priceUSD("claude-opus-4-8", usage{Read: 1_000_000}), 0.5)
	closeTo(t, priceUSD("claude-opus-4-8", usage{Out: 1_000_000}), 25)
}

// Records written before the TTL split only carry the total; bill them at the
// cheaper default rather than inflating history we cannot attribute.
func TestCacheWriteWithoutTTLSplitDefaultsTo5m(t *testing.T) {
	line := `{"timestamp":"2026-01-01T00:00:00Z","message":{"model":"claude-opus-4-8","usage":{"cache_creation_input_tokens":1000000}}}`
	_, _, u, ok := lineUsage(line)
	if !ok || u.W5m != 1_000_000 || u.W1h != 0 {
		t.Fatalf("got %+v ok=%v", u, ok)
	}
	closeTo(t, priceUSD("claude-opus-4-8", u), 6.25)
}

func TestSyntheticIsFreeNotUnpriced(t *testing.T) {
	if _, ok := lookupRate("<synthetic>"); !ok {
		t.Fatal("<synthetic> must resolve, so it is not logged as a missing price")
	}
	closeTo(t, priceUSD("<synthetic>", usage{Out: 1_000_000}), 0)
}

func TestDatedSnapshotIDResolves(t *testing.T) {
	r, ok := lookupRate("claude-haiku-4-5-20251001")
	if !ok || r.in != 1 || r.out != 5 {
		t.Fatalf("got %+v ok=%v", r, ok)
	}
}

func TestLongestModelPrefixWins(t *testing.T) {
	r, ok := lookupRate("gpt-5.6-terra-20260813")
	if !ok || r.in != 2 || r.out != 12 {
		t.Fatalf("terra suffix resolved to %+v ok=%v", r, ok)
	}
	r, ok = lookupRate("gpt-5.6-luna-20260813")
	if !ok || r.in != 0.2 || r.out != 1.2 {
		t.Fatalf("luna suffix resolved to %+v ok=%v", r, ok)
	}
}

func TestUnknownModelPricesZero(t *testing.T) {
	if _, ok := lookupRate("claude-nonexistent-9"); ok {
		t.Fatal("unknown model must report unknown so refreshDaily can log it")
	}
	closeTo(t, priceUSD("claude-nonexistent-9", usage{Out: 1_000_000}), 0)
}

func TestGPT56TerraStandardAPIEquivalentRate(t *testing.T) {
	// Official standard short-context rate: input $2/M, cached $0.20/M,
	// cache write $2.50/M, output $12/M.
	closeTo(t, priceUSD("gpt-5.6-terra", usage{In: 100_000, Read: 100_000, W5m: 50_000, Out: 20_000}), 0.585)
}

func TestGPT56AliasAndLongContextPricing(t *testing.T) {
	closeTo(t, priceUSD("gpt-5.6", usage{In: 1_000_000, Out: 1_000_000}), 38)
	closeTo(t, priceUSD("gpt-5.5", usage{In: 1000, Out: 1000}), 0.035)
}

func TestCodexLineUsageUsesLastDeltaAndAvoidsCachedDoubleCount(t *testing.T) {
	line := `{"timestamp":"2026-08-13T09:38:19.729Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":56033,"cached_input_tokens":30208,"output_tokens":544,"total_tokens":56577},"last_token_usage":{"input_tokens":32073,"cached_input_tokens":23296,"cache_write_input_tokens":1000,"output_tokens":336,"reasoning_output_tokens":178,"total_tokens":32409}}}}`
	day, u, ok := codexLineUsage(line)
	if !ok || day != "2026-08-13" {
		t.Fatalf("day=%q ok=%v", day, ok)
	}
	want := usage{In: 7777, Out: 336, Read: 23296, W5m: 1000}
	if u != want || u.total() != 32409 {
		t.Fatalf("usage=%+v total=%d, want %+v total=32409", u, u.total(), want)
	}
}

func TestLineWithoutUsageIgnored(t *testing.T) {
	if _, _, _, ok := lineUsage(`{"timestamp":"2026-07-17T09:21:00Z","type":"user"}`); ok {
		t.Fatal("a line with no usage must not count as a day")
	}
	if _, _, _, ok := lineUsage(`not json`); ok {
		t.Fatal("unparseable line must not count")
	}
}

func TestUsageDayUsesLocalCalendar(t *testing.T) {
	loc := time.FixedZone("NPT", 5*60*60+45*60)
	old := time.Local
	time.Local = loc
	t.Cleanup(func() { time.Local = old })
	day, ok := localUsageDay("2026-08-13T20:00:00Z")
	if !ok || day != "2026-08-14" {
		t.Fatalf("day=%q ok=%v, want local next day", day, ok)
	}
}
