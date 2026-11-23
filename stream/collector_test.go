package stream_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/baibeicha/flecta/stream"
)

type person struct {
	name string
	city string
	age  int
}

func people() []person {
	return []person{
		{"Ann", "Berlin", 30},
		{"Bob", "Berlin", 25},
		{"Cid", "Paris", 40},
		{"Dan", "Paris", 20},
		{"Eve", "Rome", 35},
	}
}

func TestToListCollector(t *testing.T) {
	got := stream.Of(1, 2, 3).CollectWith(stream.ToList[int]())
	if !slices.Equal(got, []int{1, 2, 3}) {
		t.Fatalf("tolist: %v", got)
	}
}

func TestToSetCollector(t *testing.T) {
	got := stream.Of("a", "b", "a").CollectWith(stream.ToSet[string]())
	if len(got) != 2 {
		t.Fatalf("toset: %v", got)
	}
	if _, ok := got["a"]; !ok {
		t.Fatalf("toset: %v", got)
	}
}

func TestToMapCollector(t *testing.T) {
	got := stream.Of(people()...).CollectWith(
		stream.ToMap(func(p person) string { return p.name }, func(p person) int { return p.age }))
	if got["Cid"] != 40 {
		t.Fatalf("tomap: %v", got)
	}
}

func TestJoiningCollector(t *testing.T) {
	got := stream.Of("a", "b", "c").CollectWith(stream.Joining(",", "[", "]"))
	if got != "[a,b,c]" {
		t.Fatalf("joining: %q", got)
	}
	empty := stream.Of[string]().CollectWith(stream.Joining(",", "[", "]"))
	if empty != "[]" {
		t.Fatalf("empty joining: %q", empty)
	}
}

func TestNumericCollectors(t *testing.T) {
	count := stream.Of(people()...).CollectWith(stream.Counting[person]())
	if count != 5 {
		t.Fatalf("count: %d", count)
	}

	sum := stream.Of(people()...).CollectWith(stream.Summing(func(p person) int { return p.age }))
	if sum != 150 {
		t.Fatalf("sum: %d", sum)
	}

	avg := stream.Of(people()...).CollectWith(stream.Averaging(func(p person) float64 { return float64(p.age) }))
	if avg != 30 {
		t.Fatalf("avg: %v", avg)
	}
}

func TestGroupingBy(t *testing.T) {
	got := stream.Of(people()...).CollectWith(stream.GroupingBy(func(p person) string { return p.city }))
	if len(got["Berlin"]) != 2 || len(got["Paris"]) != 2 || len(got["Rome"]) != 1 {
		t.Fatalf("grouping: %v", got)
	}
}

func TestGroupingByWithDownstream(t *testing.T) {
	counts := stream.Of(people()...).CollectWith(
		stream.GroupingByWith(
			func(p person) string { return p.city },
			stream.Counting[person](),
		))
	if counts["Berlin"] != 2 || counts["Rome"] != 1 {
		t.Fatalf("grouping counts: %v", counts)
	}

	names := stream.Of(people()...).CollectWith(
		stream.GroupingByWith(
			func(p person) string { return p.city },
			stream.Mapping(func(p person) string { return strings.ToUpper(p.name) }, stream.Joining(",", "", "")),
		))
	if names["Berlin"] != "ANN,BOB" {
		t.Fatalf("grouping names: %v", names)
	}
}

func TestPartitioning(t *testing.T) {
	part := stream.Of(people()...).CollectWith(
		stream.PartitioningBy(func(p person) bool { return p.age >= 30 }))
	if len(part.True) != 3 || len(part.False) != 2 {
		t.Fatalf("partition: %+v", part)
	}

	sums := stream.Of(people()...).CollectWith(
		stream.PartitioningByWith(
			func(p person) bool { return p.age >= 30 },
			stream.Summing(func(p person) int { return p.age }),
		))
	if sums.True != 105 || sums.False != 45 {
		t.Fatalf("partition sums: %+v", sums)
	}
}

func TestReducingCollector(t *testing.T) {
	got := stream.Of(1, 2, 3, 4).CollectWith(
		stream.Reducing(0, func(acc, v int) int { return acc + v }))
	if got != 10 {
		t.Fatalf("reducing: %d", got)
	}
}

func TestCollectingAndThen(t *testing.T) {
	length := stream.Of("a", "bb", "ccc").CollectWith(
		stream.CollectingAndThen(
			stream.Joining(",", "", ""),
			func(s string) int { return len(s) },
		))
	if length != 8 { // "a,bb,ccc"
		t.Fatalf("andThen: %d", length)
	}
}

func TestTeeing(t *testing.T) {
	avg := stream.Of(people()...).CollectWith(
		stream.Teeing(
			stream.Counting[person](),
			stream.Summing(func(p person) int { return p.age }),
			func(n, sum int) float64 {
				if n == 0 {
					return 0
				}
				return float64(sum) / float64(n)
			},
		))
	if avg != 30 {
		t.Fatalf("teeing: %v", avg)
	}
}

func TestFilteringCollector(t *testing.T) {
	names := stream.Of(people()...).CollectWith(
		stream.Mapping(func(p person) string { return p.name },
			stream.Filtering(func(s string) bool { return s != "Bob" }, stream.ToList[string]())))
	if slices.Contains(names, "Bob") || len(names) != 4 {
		t.Fatalf("filtering: %v", names)
	}
}

func TestParallelCollectors(t *testing.T) {
	got := stream.Range(1, 1001).Parallel(8).CollectWith(stream.ToList[int]())
	if len(got) != 1000 {
		t.Fatalf("parallel tolist: %d", len(got))
	}
	for i, v := range got {
		if v != i+1 {
			t.Fatalf("order broken at %d: %d", i, v)
		}
	}

	counts := stream.Of(people()...).Parallel(4).CollectWith(
		stream.GroupingByWith(func(p person) string { return p.city }, stream.Counting[person]()))
	if counts["Berlin"] != 2 || counts["Paris"] != 2 || counts["Rome"] != 1 {
		t.Fatalf("parallel grouping: %v", counts)
	}

	sum := stream.Range(1, 101).Parallel(8).CollectWith(stream.Summing(func(v int) int { return v }))
	if sum != 5050 {
		t.Fatalf("parallel sum: %d", sum)
	}
}
