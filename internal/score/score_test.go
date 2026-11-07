package score

import "testing"

func TestGoodClient(t *testing.T) {
	r := Client(ClientInput{Band: "na", Signal: -48, Noise: -93, TxRateKb: 573500, RxRateKb: 573500,
		IntervalSec: 60, TxBytes: 50e6, RxBytes: 5e6, TxAttempts: 10000, TxRetries: 200, TxDropped: 0, ChannelBusy: 6})
	if r.Score < 90 {
		t.Fatalf("good client scored %d: %+v", r.Score, r.Components)
	}
}

func TestIdleSlowIoTIsFine(t *testing.T) {
	// 2.4 GHz plug at 72 Mbit/s, barely any traffic: should not look bad.
	r := Client(ClientInput{Band: "ng", Signal: -62, Noise: -95, TxRateKb: 72000, RxRateKb: 65000,
		IntervalSec: 60, TxBytes: 2000, RxBytes: 3000, ChannelBusy: 35})
	if r.Score < 70 {
		t.Fatalf("idle IoT client scored %d: %+v", r.Score, r.Components)
	}
}

func TestRetriesDominate(t *testing.T) {
	r := Client(ClientInput{Band: "na", Signal: -55, Noise: -93, TxRateKb: 400000, RxRateKb: 400000,
		IntervalSec: 60, TxBytes: 100e6, RxBytes: 10e6, TxAttempts: 20000, TxRetries: 9000, ChannelBusy: 10})
	if r.Score > 55 {
		t.Fatalf("45%% retries scored %d: %+v", r.Score, r.Components)
	}
	if w := r.Worst(); w == nil || w.Name != "retries" {
		t.Fatalf("worst component = %+v", w)
	}
}

func TestFailuresCount(t *testing.T) {
	r := Client(ClientInput{Signal: -50, Noise: -95, DNSTimeouts: 4})
	if w := r.Worst(); w == nil || w.Name != "connectivity" || r.Score > 70 {
		t.Fatalf("score %d worst %+v", r.Score, w)
	}
}

func TestAggregate(t *testing.T) {
	if got := Aggregate([]int{100, 50, -1}, []int64{1e9, 1e3, 0}); got < 70 || got > 95 {
		t.Fatalf("aggregate %d", got)
	}
	if Aggregate(nil, nil) != -1 || Percentile([]int{-1}, 10) != -1 {
		t.Fatal("empty aggregate should be -1")
	}
	if p := Percentile([]int{10, 50, 90, 100}, 0); p != 10 {
		t.Fatalf("p0 = %d", p)
	}
}

func TestIdleClientWithManagementRate(t *testing.T) {
	// Idle phone: last TX at the 1 Mbit/s management rate, no deltas yet.
	r := Client(ClientInput{Band: "na", Signal: -51, Noise: -93, TxRateKb: 1000, RxRateKb: 6000,
		IntervalSec: 0, TxBytes: -1, RxBytes: -1, TxAttempts: -1, TxRetries: -1, TxDropped: -1, ChannelBusy: 6})
	if r.Score < 80 {
		t.Fatalf("idle client scored %d: %+v", r.Score, r.Components)
	}
}
