package nats

import (
	"strings"
	"testing"
	"time"

	"github.com/baibeicha/flecta/broker"
)

func TestValidSubject(t *testing.T) {
	valid := []string{"a", "a.b", "a.*", "a.>", "*", ">", "_INBOX.abc", "orders.created.eu"}
	for _, subject := range valid {
		if !validSubject(subject, true) {
			t.Errorf("validSubject(%q, true) = false", subject)
		}
	}

	invalid := []string{"", "a..b", ".a", "a.", "a.>.b", "a.>.*", "a b", "a\tb", "a\x7fb"}
	for _, subject := range invalid {
		if validSubject(subject, true) {
			t.Errorf("validSubject(%q, true) = true", subject)
		}
	}

	// Литеральный subject: маски недопустимы.
	for _, subject := range []string{"a.*", "a.>", "*", ">"} {
		if validSubject(subject, false) {
			t.Errorf("validSubject(%q, false) = true", subject)
		}
	}
	for _, subject := range []string{"a", "a.b"} {
		if !validSubject(subject, false) {
			t.Errorf("validSubject(%q, false) = false", subject)
		}
	}
}

func TestSubjectMatches(t *testing.T) {
	cases := []struct {
		pattern string
		subject string
		want    bool
	}{
		{"orders.>", "orders.created", true},
		{"orders.>", "orders.created.eu", true},
		{"orders.>", "orders", false},
		{"orders.>", "other.created", false},
		{">", "anything.at.all", true},
		{"orders.*", "orders.created", true},
		{"orders.*", "orders.created.eu", false},
		{"orders.*.dlq", "orders.created.dlq", true},
		{"orders.*.dlq", "orders.created.eu.dlq", false},
		{"orders.created", "orders.created", true},
		{"orders.>", "orders.created.dlq", true},
	}
	for _, tc := range cases {
		if got := subjectMatches(tc.pattern, tc.subject); got != tc.want {
			t.Errorf("subjectMatches(%q, %q) = %v, want %v", tc.pattern, tc.subject, got, tc.want)
		}
	}
}

func TestMergeSubjects(t *testing.T) {
	got, changed := mergeSubjects(nil, []string{"orders"})
	if !changed || len(got) != 1 || got[0] != "orders" {
		t.Fatalf("merge nil: %v (changed=%v)", got, changed)
	}

	// Покрытый маской subject не добавляется.
	got, changed = mergeSubjects([]string{"orders.>"}, []string{"orders.created"})
	if changed || len(got) != 1 || got[0] != "orders.>" {
		t.Fatalf("merge covered: %v (changed=%v)", got, changed)
	}

	// Маска вытесняет литералы, которые покрывает.
	got, changed = mergeSubjects([]string{"orders.created"}, []string{"orders.>"})
	if !changed || len(got) != 1 || got[0] != "orders.>" {
		t.Fatalf("merge wildcard: %v (changed=%v)", got, changed)
	}

	// Дубликат ничего не меняет.
	got, changed = mergeSubjects([]string{"a", "b"}, []string{"a"})
	if changed || len(got) != 2 {
		t.Fatalf("merge duplicate: %v (changed=%v)", got, changed)
	}
}

func TestExpandSubjects(t *testing.T) {
	got := expandSubjects([]string{"orders", "events.>", "jobs.*"}, DefaultDLQSuffix)
	want := []string{"orders", "orders.dlq", "events.>", "jobs.*", "jobs.*.dlq"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("expandSubjects = %v, want %v", got, want)
	}
}

func TestConsumerName(t *testing.T) {
	if got := consumerName("orders.created", "billing"); got != "billing" {
		t.Fatalf("consumerName(group) = %q", got)
	}

	sanitized := consumerName("orders.created", "billing.v1")
	again := consumerName("orders.created", "billing.v1")
	if sanitized != again {
		t.Fatalf("consumerName is unstable: %q != %q", sanitized, again)
	}
	if strings.ContainsAny(sanitized, ".*>/\\") {
		t.Fatalf("consumerName contains forbidden characters: %q", sanitized)
	}
	if !strings.HasPrefix(sanitized, anonymousPrefix) {
		t.Fatalf("consumerName prefix: %q", sanitized)
	}

	first := consumerName("orders.created", "")
	second := consumerName("orders.created", "")
	if first == second {
		t.Fatalf("anonymous consumer names collide: %q", first)
	}
	for _, name := range []string{first, second} {
		if err := validateName(name); err != nil {
			t.Fatalf("validateName(%q): %v", name, err)
		}
		if !strings.HasPrefix(name, anonymousPrefix+"orders-created-") {
			t.Fatalf("anonymous consumer name: %q", name)
		}
	}

	if err := validateName(sanitizeName("bad name")); err != nil {
		t.Fatalf("validateName(sanitizeName()): %v", err)
	}
	if err := validateName("bad.name"); err == nil {
		t.Fatal("validateName accepted a name with a dot")
	}

	// Длинная группа обрезается, но остаётся допустимым именем.
	long := consumerName("orders", strings.Repeat("a", maxNameLen+50))
	if err := validateName(long); err != nil {
		t.Fatalf("validateName(long): %v", err)
	}
	if len(long) > maxNameLen {
		t.Fatalf("long name length: %d", len(long))
	}
}

func TestNormalizeSection(t *testing.T) {
	sec, err := normalizeSection(&Section{})
	if err != nil {
		t.Fatalf("normalizeSection: %v", err)
	}
	if sec.URL != DefaultURL || sec.Stream != DefaultStream || sec.DLQSuffix != DefaultDLQSuffix {
		t.Fatalf("defaults: %+v", sec)
	}
	if sec.Retries != DefaultRetries || sec.RetryDelay != DefaultRetryDelay || sec.MaxAge != DefaultMaxAge {
		t.Fatalf("defaults: %+v", sec)
	}

	sec, err = normalizeSection(&Section{Retries: -1, DLQSuffix: "dead", Subjects: []string{" a ", "a", ""}})
	if err != nil {
		t.Fatalf("normalizeSection: %v", err)
	}
	if sec.Retries != 0 {
		t.Fatalf("negative retries: %d", sec.Retries)
	}
	if sec.DLQSuffix != ".dead" {
		t.Fatalf("dlq suffix: %q", sec.DLQSuffix)
	}
	if len(sec.Subjects) != 1 || sec.Subjects[0] != "a" {
		t.Fatalf("subjects: %v", sec.Subjects)
	}

	if _, err := normalizeSection(&Section{Subjects: []string{"a..b"}}); err == nil {
		t.Fatal("normalizeSection accepted an invalid subject")
	}
	if _, err := normalizeSection(&Section{DLQSuffix: "a b"}); err == nil {
		t.Fatal("normalizeSection accepted an invalid dlq suffix")
	}

	// Входная секция не мутируется.
	original := &Section{Retries: 0}
	if _, err := normalizeSection(original); err != nil {
		t.Fatal(err)
	}
	if original.Retries != 0 || original.URL != "" {
		t.Fatalf("normalizeSection mutated input: %+v", original)
	}
}

func TestSubOptionsFromSection(t *testing.T) {
	b := &Broker{retries: 7, retryDelay: 250 * time.Millisecond}
	opts := b.subOptions(nil)
	if opts.MaxRetries != 7 || opts.RetryDelay != 250*time.Millisecond || opts.Workers != 1 {
		t.Fatalf("section defaults: %+v", opts)
	}

	opts = b.subOptions([]broker.SubOption{broker.MaxRetries(0)})
	if opts.MaxRetries != 0 {
		t.Fatalf("explicit MaxRetries(0) lost: %+v", opts)
	}

	opts = b.subOptions(nil)
	if opts.Workers != 1 || opts.Buffer != 64 {
		t.Fatalf("normalized defaults: %+v", opts)
	}
}

func TestDLQTopic(t *testing.T) {
	b := &Broker{dlqSuffix: ".dlq"}
	if got := b.dlqTopic("orders.created", ""); got != "orders.created.dlq" {
		t.Fatalf("default dlq topic: %q", got)
	}
	if got := b.dlqTopic("orders.created", "dead"); got != "dead" {
		t.Fatalf("explicit dlq topic: %q", got)
	}
	if got := b.dlqTopic("orders.>", ""); got != "" {
		t.Fatalf("wildcard dlq topic: %q", got)
	}

	// DLQ-топик не получает DLQ — ни по умолчанию, ни с явным WithDLQ:
	// иначе каскад <subject>.dlq.dlq растёт с каждой ошибкой обработчика DLQ.
	for _, custom := range []string{"", "dead.orders"} {
		if got := b.dlqTopic("orders.created.dlq", custom); got != "" {
			t.Fatalf("DLQ-топик (custom=%q): dlq = %q, want пусто", custom, got)
		}
	}
	if got := (&Broker{dlqSuffix: ""}).dlqTopic("orders.created.dlq", ""); got != "orders.created.dlq" {
		t.Fatalf("без суффикса DLQ-темы неотличимы: %q", got)
	}
}
