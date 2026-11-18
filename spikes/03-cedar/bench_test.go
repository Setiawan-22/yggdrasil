package cedarspike

import (
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cedar-policy/cedar-go"
)

var benchSink cedar.Decision

func mixedBenchmarkRequests() []cedar.Request {
	return []cedar.Request{
		req("Ygg::User", "user-01", "approve", "ticket-01"),
		req("Ygg::User", "user-01", "approve", "ticket-02"),
		req("Ygg::User", "user-02", "update", "ticket-01"),
		req("Ygg::ServiceAccount", "sa-01", "webhook_ingest", "ticket-01"),
		req("Ygg::ServiceAccount", "sa-01", "webhook_ingest", "ticket-07"),
		req("Ygg::System", "sys-01", "system_sweep", "ticket-04"),
		req("Ygg::System", "sys-01", "approve", "ticket-06"),
	}
}

func setupBenchEngine(b *testing.B, policyCount int) (*Engine, cedar.EntityMap, []cedar.Request) {
	b.Helper()
	eng, err := NewEngine(BuildBenchmarkPolicies(policyCount))
	if err != nil {
		b.Fatalf("NewEngine(%d) failed: %v", policyCount, err)
	}
	return eng, BuildEntities(), mixedBenchmarkRequests()
}

func runSequentialBench(b *testing.B, policyCount int) {
	eng, entities, reqs := setupBenchEngine(b, policyCount)
	b.ReportAllocs()
	b.ResetTimer()

	var d cedar.Decision
	for i := range b.N {
		var err error
		d, _, err = eng.Evaluate(reqs[i%len(reqs)], entities)
		if err != nil {
			b.Fatal(err)
		}
	}
	benchSink = d
}

func runParallelBench(b *testing.B, policyCount int) {
	eng, entities, reqs := setupBenchEngine(b, policyCount)
	b.ReportAllocs()
	b.ResetTimer()

	b.RunParallel(func(pb *testing.PB) {
		i := 0
		var d cedar.Decision
		for pb.Next() {
			var err error
			d, _, err = eng.Evaluate(reqs[i%len(reqs)], entities)
			if err != nil {
				b.Error(err)
				return
			}
			i++
		}
		benchSink = d
	})
}

func runPercentileBench(b *testing.B, policyCount int) {
	eng, entities, reqs := setupBenchEngine(b, policyCount)
	samples := make([]int64, b.N)

	b.ReportAllocs()
	b.ResetTimer()

	var d cedar.Decision
	for i := range b.N {
		start := time.Now()
		var err error
		d, _, err = eng.Evaluate(reqs[i%len(reqs)], entities)
		samples[i] = time.Since(start).Nanoseconds()
		if err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	benchSink = d
	reportPercentiles(b, samples)
}

func runParallelPercentileBench(b *testing.B, policyCount int) {
	eng, entities, reqs := setupBenchEngine(b, policyCount)
	var (
		mu      sync.Mutex
		samples = make([]int64, 0, b.N)
	)

	b.ReportAllocs()
	b.ResetTimer()

	b.RunParallel(func(pb *testing.PB) {
		local := make([]int64, 0, 256)
		i := 0
		var d cedar.Decision
		for pb.Next() {
			start := time.Now()
			var err error
			d, _, err = eng.Evaluate(reqs[i%len(reqs)], entities)
			local = append(local, time.Since(start).Nanoseconds())
			if err != nil {
				b.Error(err)
				return
			}
			i++
		}
		benchSink = d
		mu.Lock()
		samples = append(samples, local...)
		mu.Unlock()
	})
	b.StopTimer()
	reportPercentiles(b, samples)
}

func reportPercentiles(b *testing.B, samples []int64) {
	b.Helper()
	if len(samples) == 0 {
		return
	}
	slices.Sort(samples)
	var sum int64
	for _, v := range samples {
		sum += v
	}
	avg := float64(sum) / float64(len(samples))
	p50 := float64(samples[int(float64(len(samples)-1)*0.50)])
	p99 := float64(samples[int(float64(len(samples)-1)*0.99)])

	b.ReportMetric(avg, "avg-ns/op")
	b.ReportMetric(p50, "p50-ns/op")
	b.ReportMetric(p99, "p99-ns/op")
}

func BenchmarkEvaluate_120Policies(b *testing.B) {
	runSequentialBench(b, 120)
}

func BenchmarkEvaluate_120Policies_Parallel(b *testing.B) {
	runParallelBench(b, 120)
}

func BenchmarkEvaluate_1000Policies(b *testing.B) {
	runSequentialBench(b, 1000)
}

func BenchmarkEvaluate_1000Policies_Parallel(b *testing.B) {
	runParallelBench(b, 1000)
}

func BenchmarkPercentiles_120Policies(b *testing.B) {
	runPercentileBench(b, 120)
}

func BenchmarkPercentiles_120Policies_Parallel(b *testing.B) {
	runParallelPercentileBench(b, 120)
}

func BenchmarkPercentiles_1000Policies(b *testing.B) {
	runPercentileBench(b, 1000)
}

func BenchmarkPercentiles_1000Policies_Parallel(b *testing.B) {
	runParallelPercentileBench(b, 1000)
}
