// Package metrics — сбор и экспозиция метрик в формате Prometheus для flecta.
//
// Реестр хранит counter, gauge и histogram в памяти под мьютексом, не
// запускает фоновых горутин и не требует сторонних зависимостей.
// Экспозиция (/metrics по умолчанию) отдаётся в Prometheus text exposition
// format 0.0.4: метрики и лейблы выводятся в детерминированном порядке
// (имена метрик и лейблов сортируются), значения лейблов экранируются,
// у каждой метрики есть директивы # HELP и # TYPE. На каждом скрейпе
// добавляются runtime-метрики go_goroutines и go_memstats_alloc_bytes.
//
// HTTP-middleware собирает:
//
//	flecta_http_requests_total{method,route,status}            counter
//	flecta_http_request_duration_seconds{method,route,status}  histogram
//
// с границами 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, +Inf.
//
// Через наблюдателя брокера (broker.Observer) собираются операции
// publish/handle/retry/dlq:
//
//	flecta_broker_operations_total{broker,topic,op,result}         counter
//	flecta_broker_operation_duration_seconds{broker,topic,op}      histogram
//
// где result — "ok" или "error"; у событий retry и dlq ошибкой считается
// неудачная переопубликация, а не причина отказа обработчика.
//
// В лейбле route middleware пишет шаблон маршрута из web.RoutePattern(ctx)
// (например, /users/{id}); если шаблона нет — а это, в частности, 404/405, —
// пишется фиксированное значение "unmatched". Сам путь запроса лейблом не
// становится, поэтому произвольные URL не создают новых серий.
//
// Кардинальность дополнительно ограничена max_series (в Section, по
// умолчанию 1000): после лимита уникальных серий метрики значение лейбла
// route заменяется на "other", а жёсткий потолок 2×max_series (other-серии
// на разные method/status) не даёт памяти расти неограниченно. Для метрик
// без лейбла route новые серии сверх лимита отбрасываются.
//
// Имена метрик должны соответствовать [a-zA-Z_:][a-zA-Z0-9_:]*, имена
// лейблов — [a-zA-Z_][a-zA-Z0-9_]* (по конвенции Prometheus имена counter'ов
// оканчиваются на "_total"). Лейблы с префиксом "__" и лейбл "le" в
// histogram зарезервированы. Некорректные имена метрик и лейблов
// игнорируются (методы реестра не возвращают ошибку); при повторной
// регистрации имени с другим типом сохраняется первый тип, HELP берётся
// из первой непустой регистрации.
//
// Пример:
//
//	reg := metrics.NewRegistry()
//	reg.Inc("orders_created_total", "Created orders.", map[string]string{"region": "eu"})
//	reg.Observe("orders_processing_seconds", "Order processing time.", nil, 25*time.Millisecond)
//
//	mux := http.NewServeMux()
//	handler := reg.Middleware()(mux) // HTTP-метрики
//	http.Handle("/metrics", reg.Handler())
//
// В flecta-приложении metrics.Enable() регистрирует секцию flecta.metrics,
// реестр *Registry и endpoint *Endpoint. Маршрут /metrics выключен по
// умолчанию и включается явно: "metrics": {"enabled": true}.
package metrics

import (
	"bytes"
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/netip"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/broker"
	"github.com/baibeicha/flecta/cache"
	"github.com/baibeicha/flecta/config"
	"github.com/baibeicha/flecta/db"
	"github.com/baibeicha/flecta/httpc"
	"github.com/baibeicha/flecta/web"
)

const (
	// defaultPath — путь экспозиции по умолчанию.
	defaultPath = "/metrics"

	// contentType — Content-Type экспозиции Prometheus text 0.0.4.
	contentType = "text/plain; version=0.0.4; charset=utf-8"

	// Имена и HELP встроенных HTTP-метрик.
	httpRequestsName = "flecta_http_requests_total"
	httpRequestsHelp = "Total number of HTTP requests handled by the web server."
	httpDurationName = "flecta_http_request_duration_seconds"
	httpDurationHelp = "HTTP request duration in seconds."

	// Имена и HELP метрик БД (через db.Observer).
	dbQueriesName  = "flecta_db_queries_total"
	dbQueriesHelp  = "Total number of database operations."
	dbDurationName = "flecta_db_query_duration_seconds"
	dbDurationHelp = "Database operation duration in seconds."

	// Имена и HELP метрик кэша (через cache.Observer).
	cacheRequestsName = "flecta_cache_requests_total"
	cacheRequestsHelp = "Total number of cache operations."
	cacheLoadName     = "flecta_cache_load_duration_seconds"
	cacheLoadHelp     = "Cache load (miss) duration in seconds."

	// Имена и HELP метрик исходящих HTTP-запросов (через httpc.Observer).
	httpClientName    = "flecta_http_client_requests_total"
	httpClientHelp    = "Total number of outbound HTTP requests."
	httpClientDurName = "flecta_http_client_request_duration_seconds"
	httpClientDurHelp = "Outbound HTTP request duration in seconds."

	// Имена и HELP метрик брокера (через broker.Observer).
	brokerOpsName   = "flecta_broker_operations_total"
	brokerOpsHelp   = "Total number of broker operations."
	brokerOpDurName = "flecta_broker_operation_duration_seconds"
	brokerOpDurHelp = "Broker operation duration in seconds."

	// defaultMaxSeries — предел числа серий одной метрики по умолчанию.
	defaultMaxSeries = 1000

	// unmatchedRoute — значение route, когда шаблон маршрута недоступен
	// (404/405 и вызовы middleware вне web.Router).
	unmatchedRoute = "unmatched"
	// otherRoute — значение route для серий сверх лимита max_series.
	otherRoute = "other"
)

// durationBuckets — верхние границы histogram длительности HTTP-запроса
// в секундах. Значение +Inf добавляется при экспозиции неявно.
var durationBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5}

// Section — секция конфига flecta.metrics.
//
// Экспозиция /metrics выключена по умолчанию: Enabled включается явно
// ("enabled": true), потому что метрики раскрывают маршруты и нагрузку.
//
// MaxSeries задаёт предел числа уникальных серий одной метрики (по умолчанию
// 1000). Сверх лимита серии HTTP-метрик сворачиваются в route="other", поэтому
// число путей не влияет на память; см. документацию пакета.
type Section struct {
	Path      string `json:"path" default:"/metrics"`
	Enabled   bool   `json:"enabled" default:"false"`
	MaxSeries int    `json:"max_series" default:"1000"`
	// AllowCIDR — IP-сети, которым разрешён доступ к /metrics. Пусто — без
	// ограничения по IP (тогда настоятельно рекомендуется Token).
	AllowCIDR []string `json:"allow_cidr"`
	// Token — статический токен для /metrics: заголовок X-Metrics-Token или
	// Authorization: Bearer. Пусто — токен не проверяется.
	Token config.Secret `json:"token"`
}

// Ошибки конфигурации.
var (
	// ErrNilRegistry возвращается New, если реестр не передан.
	ErrNilRegistry = errors.New("metrics: nil registry")

	// ErrInvalidPath возвращается New, если Path не начинается с "/".
	ErrInvalidPath = errors.New("metrics: path must start with \"/\"")
)

// ─── хранилище ────────────────────────────────────────────────────────────

// metricKind — тип метрики.
type metricKind uint8

const (
	counterKind metricKind = iota + 1
	gaugeKind
	histogramKind
)

// String возвращает имя типа для директивы # TYPE.
func (k metricKind) String() string {
	switch k {
	case counterKind:
		return "counter"
	case gaugeKind:
		return "gauge"
	case histogramKind:
		return "histogram"
	}
	return "untyped"
}

// label — пара имя/значение лейбла.
type label struct {
	name  string
	value string
}

// series — одна серия метрики: набор лейблов и значения.
type series struct {
	labels []label

	// value — значение counter/gauge.
	value float64

	// buckets — некумулятивные счётчики попаданий в границы durationBuckets;
	// наблюдения выше последней границы учитываются только в count (+Inf).
	buckets []uint64
	count   uint64
	sum     float64
}

// family — метрика с одним именем и типом.
type family struct {
	kind   metricKind
	help   string
	series map[string]*series
}

// Registry — потокобезопасный реестр метрик. Нулевое значение готово к
// использованию; NewRegistry нужен для регистрации в DI.
type Registry struct {
	mu       sync.Mutex
	families map[string]*family

	// maxSeries — предел числа серий одной метрики; 0 означает
	// defaultMaxSeries.
	maxSeries int
}

// NewRegistry создаёт пустой реестр.
func NewRegistry() *Registry {
	return &Registry{
		families:  make(map[string]*family),
		maxSeries: defaultMaxSeries,
	}
}

// SetMaxSeries задаёт предел числа уникальных серий одной метрики. Значение
// <= 0 возвращает предел по умолчанию (1000). Метод вызывается при сборке
// приложения (New применяет Section.MaxSeries); во время обслуживания
// запросов менять предел не следует.
func (r *Registry) SetMaxSeries(n int) {
	if r == nil {
		return
	}
	if n <= 0 {
		n = defaultMaxSeries
	}
	r.mu.Lock()
	r.maxSeries = n
	r.mu.Unlock()
}

// limit возвращает действующий предел серий. Вызывается под r.mu.
func (r *Registry) limit() int {
	if r.maxSeries > 0 {
		return r.maxSeries
	}
	return defaultMaxSeries
}

// hardLimit — потолок общего числа серий: max_series реальных route плюс
// столько же other-серий на разные комбинации остальных лейблов. Нужен, чтобы
// даже перебор method/status не приводил к неограниченному росту памяти.
func (r *Registry) hardLimit() int {
	limit := r.limit()
	if limit > int(^uint(0)>>1)/2 {
		return limit
	}
	return 2 * limit
}

// update применяет изменение к серии под мьютексом, создавая метрику и
// серию при первом обращении. Некорректные имена и конфликты типов
// игнорируются.
func (r *Registry) update(name, help string, labels map[string]string, kind metricKind, fn func(*series)) {
	if r == nil || !validMetricName(name) {
		return
	}
	ls, ok := normalizeLabels(labels)
	if !ok {
		return
	}
	// le — служебный лейбл bucket-серий, пользовательский le сломал бы
	// экспозицию histogram.
	if kind == histogramKind && hasLabel(ls, "le") {
		return
	}
	key := seriesKey(ls)

	r.mu.Lock()
	defer r.mu.Unlock()

	if r.families == nil {
		r.families = make(map[string]*family)
	}
	f := r.families[name]
	switch {
	case f == nil:
		f = &family{kind: kind, help: help, series: make(map[string]*series)}
		r.families[name] = f
	case f.kind != kind:
		// Тип метрики фиксируется первым обращением.
		return
	case f.help == "" && help != "":
		f.help = help
	}

	s := f.series[key]
	if s == nil && len(f.series) >= r.limit() {
		// Лимит исчерпан: новые route-значения сворачиваются в "other".
		// Метрики без route после лимита новые серии не создают вовсе.
		alt, ok := routeToOther(ls)
		if !ok {
			return
		}
		ls = alt
		key = seriesKey(ls)
		s = f.series[key]
		if s == nil && len(f.series) >= r.hardLimit() {
			return
		}
	}
	if s == nil {
		s = &series{labels: ls}
		if kind == histogramKind {
			s.buckets = make([]uint64, len(durationBuckets))
		}
		f.series[key] = s
	}
	fn(s)
}

// routeToOther заменяет значение лейбла route на "other" и сообщает, есть ли
// такой лейбл. Исходный срез не меняется: серии делят его без копирования.
func routeToOther(labels []label) ([]label, bool) {
	for i, l := range labels {
		if l.name != "route" {
			continue
		}
		if l.value == otherRoute {
			return labels, true
		}
		out := append([]label(nil), labels...)
		out[i].value = otherRoute
		return out, true
	}
	return nil, false
}

// Inc увеличивает counter на единицу.
//
// help используется при первой регистрации имени метрики; labels
// сортируются при экспозиции. Если имя или лейблы некорректны, вызов
// игнорируется.
func (r *Registry) Inc(name, help string, labels map[string]string) {
	r.update(name, help, labels, counterKind, func(s *series) {
		s.value++
	})
}

// Set устанавливает значение gauge.
//
// help используется при первой регистрации имени метрики; labels
// сортируются при экспозиции. Если имя или лейблы некорректны, вызов
// игнорируется.
func (r *Registry) Set(name, help string, labels map[string]string, value float64) {
	r.update(name, help, labels, gaugeKind, func(s *series) {
		s.value = value
	})
}

// Observe добавляет длительность в histogram. Отрицательные значения
// приводятся к нулю.
//
// help используется при первой регистрации имени метрики; labels
// сортируются при экспозиции. Если имя или лейблы некорректны, вызов
// игнорируется.
func (r *Registry) Observe(name, help string, labels map[string]string, d time.Duration) {
	seconds := d.Seconds()
	if seconds < 0 {
		seconds = 0
	}
	r.update(name, help, labels, histogramKind, func(s *series) {
		s.count++
		s.sum += seconds
		for i, bound := range durationBuckets {
			if seconds <= bound {
				s.buckets[i]++
				return
			}
		}
		// Больше последней границы — только +Inf (count).
	})
}

// normalizeLabels проверяет имена лейблов и сортирует их по имени.
// Второй результат — false, если хотя бы одно имя некорректно.
func normalizeLabels(labels map[string]string) ([]label, bool) {
	if len(labels) == 0 {
		return nil, true
	}
	out := make([]label, 0, len(labels))
	for name, value := range labels {
		if !validLabelName(name) {
			return nil, false
		}
		out = append(out, label{name: name, value: value})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out, true
}

// seriesKey строит стабильный ключ серии по отсортированным лейблам.
func seriesKey(labels []label) string {
	if len(labels) == 0 {
		return ""
	}
	var b strings.Builder
	for _, l := range labels {
		b.WriteString(l.name)
		b.WriteByte(0)
		b.WriteString(l.value)
		b.WriteByte(0)
	}
	return b.String()
}

// hasLabel сообщает, есть ли лейбл с указанным именем.
func hasLabel(labels []label, name string) bool {
	for _, l := range labels {
		if l.name == name {
			return true
		}
	}
	return false
}

// validMetricName проверяет имя метрики: [a-zA-Z_:][a-zA-Z0-9_:]*.
func validMetricName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c == '_', c == ':':
		case c >= '0' && c <= '9' && i > 0:
		default:
			return false
		}
	}
	return true
}

// validLabelName проверяет имя лейбла: [a-zA-Z_][a-zA-Z0-9_]* без
// зарезервированного префикса "__".
func validLabelName(name string) bool {
	if name == "" || strings.HasPrefix(name, "__") {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c == '_':
		case c >= '0' && c <= '9' && i > 0:
		default:
			return false
		}
	}
	return true
}

// ─── экспозиция ───────────────────────────────────────────────────────────

// familyView — снимок метрики для экспозиции.
type familyView struct {
	name   string
	help   string
	kind   metricKind
	series []seriesView
}

// seriesView — снимок серии для экспозиции.
type seriesView struct {
	labels  []label
	value   float64
	buckets []uint64
	count   uint64
	sum     float64
}

// snapshot копирует состояние реестра под мьютексом и сортирует метрики
// по имени и серии по набору лейблов. Копирование позволяет форматировать
// вывод уже без блокировки.
func (r *Registry) snapshot() []familyView {
	if r == nil {
		return nil
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	views := make([]familyView, 0, len(r.families))
	for name, f := range r.families {
		v := familyView{
			name:   name,
			help:   f.help,
			kind:   f.kind,
			series: make([]seriesView, 0, len(f.series)),
		}
		keys := make([]string, 0, len(f.series))
		for key := range f.series {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			s := f.series[key]
			sv := seriesView{
				labels: append([]label(nil), s.labels...),
				value:  s.value,
				count:  s.count,
				sum:    s.sum,
			}
			if f.kind == histogramKind {
				sv.buckets = append([]uint64(nil), s.buckets...)
			}
			v.series = append(v.series, sv)
		}
		views = append(views, v)
	}
	sort.Slice(views, func(i, j int) bool { return views[i].name < views[j].name })
	return views
}

// Sample — значение одной серии реестра, отданное методом Snapshot.
type Sample struct {
	// Name — имя метрики.
	Name string

	// Type — тип метрики: "counter", "gauge" или "histogram".
	Type string

	// Labels — лейблы серии; nil, если их нет. Карта не разделяется между
	// сэмплами и реестром, поэтому её можно менять.
	Labels map[string]string

	// Value — значение: для counter и gauge — текущее значение, для
	// histogram — число наблюдений. Сумма и bucket-серии histogram в
	// Snapshot не входят: они остаются в Prometheus-экспозиции.
	Value float64
}

// Snapshot отдаёт текущие значения всех серий реестра.
//
// Набор строк повторяет то, что видно в Prometheus-экспозиции: counter и
// gauge отдают значение, histogram — число наблюдений. К метрикам реестра
// добавляются runtime-метрики процесса (go_goroutines,
// go_memstats_alloc_bytes); если в реестре зарегистрирована метрика с тем же
// именем, она важнее runtime-метрики.
//
// В отличие от Gather/Handler экспозиция в текстовом формате не строится:
// метод нужен мостам в другие системы (например, OTel-метрики), которым нужны
// значения, а не текст. Результат — копия: изменение Labels не меняет реестр.
// Сэмплы отсортированы по имени метрики, серии внутри метрики — по набору
// лейблов. Для nil-реестра возвращается nil.
func (r *Registry) Snapshot() []Sample {
	if r == nil {
		return nil
	}

	views := r.snapshot()
	seen := make(map[string]bool, len(views)+2)
	out := make([]Sample, 0, len(views))
	for i := range views {
		v := &views[i]
		seen[v.name] = true
		for _, s := range v.series {
			sample := Sample{
				Name:  v.name,
				Type:  v.kind.String(),
				Value: sampleValue(v.kind, s),
			}
			if len(s.labels) > 0 {
				sample.Labels = make(map[string]string, len(s.labels))
				for _, l := range s.labels {
					sample.Labels[l.name] = l.value
				}
			}
			out = append(out, sample)
		}
	}
	for _, v := range runtimeViews() {
		if seen[v.name] {
			continue
		}
		for _, s := range v.series {
			out = append(out, Sample{Name: v.name, Type: v.kind.String(), Value: s.value})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// sampleValue переводит снимок серии в одно число для Snapshot.
func sampleValue(kind metricKind, s seriesView) float64 {
	if kind == histogramKind {
		return float64(s.count)
	}
	return s.value
}

// runtimeViews возвращает runtime-метрики текущего процесса. Они не
// хранятся в реестре и пересчитываются на каждом скрейпе.
func runtimeViews() []familyView {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return []familyView{
		{
			name:   "go_goroutines",
			help:   "Number of goroutines that currently exist.",
			kind:   gaugeKind,
			series: []seriesView{{value: float64(runtime.NumGoroutine())}},
		},
		{
			name:   "go_memstats_alloc_bytes",
			help:   "Number of bytes allocated in heap and currently in use.",
			kind:   gaugeKind,
			series: []seriesView{{value: float64(ms.Alloc)}},
		},
	}
}

// gather рендерит экспозицию: метрики реестра плюс runtime-метрики,
// отсортированные по имени.
func (r *Registry) gather() []byte {
	views := r.snapshot()

	seen := make(map[string]bool, len(views)+2)
	for _, v := range views {
		seen[v.name] = true
	}
	for _, v := range runtimeViews() {
		// Метрика пользователя с тем же именем важнее runtime-метрики:
		// дублировать семейство в экспозиции нельзя.
		if seen[v.name] {
			continue
		}
		views = append(views, v)
		seen[v.name] = true
	}
	sort.Slice(views, func(i, j int) bool { return views[i].name < views[j].name })

	var b bytes.Buffer
	for i := range views {
		writeFamily(&b, &views[i])
	}
	return b.Bytes()
}

// writeFamily пишет HELP/TYPE и все серии метрики.
func writeFamily(b *bytes.Buffer, f *familyView) {
	b.WriteString("# HELP ")
	b.WriteString(f.name)
	if f.help != "" {
		b.WriteByte(' ')
		b.WriteString(escapeHelp(f.help))
	}
	b.WriteByte('\n')

	b.WriteString("# TYPE ")
	b.WriteString(f.name)
	b.WriteByte(' ')
	b.WriteString(f.kind.String())
	b.WriteByte('\n')

	if f.kind == histogramKind {
		for _, s := range f.series {
			writeHistogram(b, f.name, s)
		}
		return
	}
	for _, s := range f.series {
		b.WriteString(f.name)
		writeLabelSet(b, s.labels, "", "")
		b.WriteByte(' ')
		b.WriteString(formatFloat(s.value))
		b.WriteByte('\n')
	}
}

// writeHistogram пишет bucket-серии (кумулятивно), sum и count.
func writeHistogram(b *bytes.Buffer, name string, s seriesView) {
	var cumulative uint64
	for i, bound := range durationBuckets {
		if i < len(s.buckets) {
			cumulative += s.buckets[i]
		}
		b.WriteString(name)
		b.WriteString("_bucket")
		writeLabelSet(b, s.labels, "le", formatFloat(bound))
		b.WriteByte(' ')
		b.WriteString(strconv.FormatUint(cumulative, 10))
		b.WriteByte('\n')
	}
	b.WriteString(name)
	b.WriteString("_bucket")
	writeLabelSet(b, s.labels, "le", "+Inf")
	b.WriteByte(' ')
	b.WriteString(strconv.FormatUint(s.count, 10))
	b.WriteByte('\n')

	b.WriteString(name)
	b.WriteString("_sum")
	writeLabelSet(b, s.labels, "", "")
	b.WriteByte(' ')
	b.WriteString(formatFloat(s.sum))
	b.WriteByte('\n')

	b.WriteString(name)
	b.WriteString("_count")
	writeLabelSet(b, s.labels, "", "")
	b.WriteByte(' ')
	b.WriteString(strconv.FormatUint(s.count, 10))
	b.WriteByte('\n')
}

// writeLabelSet пишет {name="value",...}; extraName добавляется последним
// (так выводится служебный лейбл le у bucket-серий).
func writeLabelSet(b *bytes.Buffer, labels []label, extraName, extraValue string) {
	if len(labels) == 0 && extraName == "" {
		return
	}
	b.WriteByte('{')
	first := true
	for _, l := range labels {
		if !first {
			b.WriteByte(',')
		}
		first = false
		b.WriteString(l.name)
		b.WriteString(`="`)
		b.WriteString(escapeLabelValue(l.value))
		b.WriteByte('"')
	}
	if extraName != "" {
		if !first {
			b.WriteByte(',')
		}
		b.WriteString(extraName)
		b.WriteString(`="`)
		b.WriteString(escapeLabelValue(extraValue))
		b.WriteByte('"')
	}
	b.WriteByte('}')
}

// formatFloat форматирует значение для text exposition format.
func formatFloat(v float64) string {
	switch {
	case math.IsNaN(v):
		return "NaN"
	case math.IsInf(v, 1):
		return "+Inf"
	case math.IsInf(v, -1):
		return "-Inf"
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}

// escapeLabelValue экранирует значение лейбла: обратный слэш, кавычку и
// перевод строки.
func escapeLabelValue(s string) string {
	if !strings.ContainsAny(s, "\\\"\n") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 8)
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

// escapeHelp экранирует HELP: обратный слэш и перевод строки.
func escapeHelp(s string) string {
	if !strings.ContainsAny(s, "\\\n") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 8)
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

// Handler отдаёт метрики в Prometheus text exposition format 0.0.4.
// Значения собираются на каждый запрос; на скрейпе к ним добавляются
// go_goroutines и go_memstats_alloc_bytes.
func (r *Registry) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		body := r.gather()
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
	})
}

// ─── HTTP-middleware ──────────────────────────────────────────────────────

// statusRecorder запоминает финальный статус ответа, не меняя поведение
// исходного writer.
type statusRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

// WriteHeader запоминает первый финальный (не 1xx) статус.
func (w *statusRecorder) WriteHeader(code int) {
	if code >= 100 && code < 200 {
		// Информационные ответы (например, 103 Early Hints) не являются
		// финальным статусом запроса.
		w.ResponseWriter.WriteHeader(code)
		return
	}
	if !w.wroteHeader {
		w.status = code
		w.wroteHeader = true
	}
	w.ResponseWriter.WriteHeader(code)
}

// Write запоминает неявный 200, если заголовок ещё не отправлен.
func (w *statusRecorder) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.status = http.StatusOK
		w.wroteHeader = true
	}
	return w.ResponseWriter.Write(p)
}

// Flush прокидывает flush в исходный writer (SSE и стриминг).
func (w *statusRecorder) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap даёт http.ResponseController доступ к исходному ResponseWriter.
func (w *statusRecorder) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// Middleware собирает HTTP-метрики:
//
//	flecta_http_requests_total{method,route,status}
//	flecta_http_request_duration_seconds{method,route,status}
//
// Значение route — шаблон маршрута из web.RoutePattern(ctx) (например
// /users/{id}); если шаблона нет (404/405, вызов вне web.Router), route равен
// "unmatched". Путь запроса (r.URL.Path) в лейбл не попадает, поэтому
// произвольные URL не создают серий. Число серий каждой метрики ограничено
// Section.MaxSeries: после лимита route заменяется на "other". Если хендлер
// паникует, запрос учитывается со статусом 500 (пока заголовок ещё не
// отправлен), а паника пробрасывается дальше.
func (r *Registry) Middleware() web.Middleware {
	if r == nil {
		return func(next http.Handler) http.Handler { return next }
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			start := time.Now()
			sw := &statusRecorder{ResponseWriter: w}

			defer func() {
				status := sw.status
				if p := recover(); p != nil {
					if status == 0 {
						status = http.StatusInternalServerError
					}
					r.collect(req, status, time.Since(start))
					panic(p)
				}
				if status == 0 {
					status = http.StatusOK
				}
				r.collect(req, status, time.Since(start))
			}()

			next.ServeHTTP(sw, req)
		})
	}
}

// collect записывает запрос в counter и histogram.
func (r *Registry) collect(req *http.Request, status int, d time.Duration) {
	var method string
	route := unmatchedRoute
	if req != nil {
		method = req.Method
		if pattern := web.RoutePattern(req.Context()); pattern != "" {
			route = pattern
		}
	}
	labels := map[string]string{
		"method": method,
		"route":  route,
		"status": strconv.Itoa(status),
	}
	r.Inc(httpRequestsName, httpRequestsHelp, labels)
	r.Observe(httpDurationName, httpDurationHelp, labels, d)
}

// ─── flecta-модуль ────────────────────────────────────────────────────────

// Endpoint регистрирует GET <Path> с экспозицией реестра.
type Endpoint struct {
	reg  *Registry
	cfg  Section
	nets []netip.Prefix
}

// New создаёт endpoint и применяет значения по умолчанию: nil-конфиг
// даёт Path "/metrics", Enabled false (экспозиция выключена) и MaxSeries 1000;
// у непустого конфига пустой Path заменяется на "/metrics", MaxSeries <= 0 —
// на 1000, а Enabled берётся как есть (true включает маршрут). В
// flecta-приложении секция приходит из конфигурации, где тег default:"false"
// выключает модуль, а явное "enabled": true включает.
//
// Действующий MaxSeries применяется к реестру через SetMaxSeries, поэтому
// лимит кардинальности виден и HTTP-middleware этого реестра.
//
// Путь обязан начинаться с "/", иначе возвращается ErrInvalidPath.
func New(reg *Registry, cfg *Section) (*Endpoint, error) {
	if reg == nil {
		return nil, ErrNilRegistry
	}
	section := Section{Path: defaultPath, Enabled: false, MaxSeries: defaultMaxSeries}
	if cfg != nil {
		section = *cfg
		if section.Path == "" {
			section.Path = defaultPath
		}
	}
	if section.MaxSeries <= 0 {
		section.MaxSeries = defaultMaxSeries
	}
	if !strings.HasPrefix(section.Path, "/") {
		return nil, fmt.Errorf("%w: %q", ErrInvalidPath, section.Path)
	}
	reg.SetMaxSeries(section.MaxSeries)
	var nets []netip.Prefix
	for _, raw := range section.AllowCIDR {
		prefix, err := netip.ParsePrefix(strings.TrimSpace(raw))
		if err != nil {
			return nil, fmt.Errorf("metrics: allow_cidr %q is not a CIDR network", raw)
		}
		nets = append(nets, prefix.Masked())
	}
	if section.Enabled && len(nets) == 0 && section.Token.Reveal() == "" {
		slog.Warn("metrics: /metrics is enabled without allow_cidr or token; restrict it to a private listener or set a guard")
	}
	return &Endpoint{reg: reg, cfg: section, nets: nets}, nil
}

// Routes регистрирует GET cfg.Path с web.Raw(reg.Handler()).
// Если Enabled=false, маршрут не регистрируется.
func (e *Endpoint) Routes(r *web.Router) {
	if e == nil || r == nil || e.reg == nil || !e.cfg.Enabled {
		return
	}
	h := http.Handler(e.reg.Handler())
	if len(e.nets) > 0 || e.cfg.Token.Reveal() != "" {
		h = e.guard(h)
	}
	r.GET(e.cfg.Path, web.Raw(h))
}

// guard ограничивает /metrics по CIDR и/или токену. Пустой RemoteAddr или
// неверный токен — 403; заголовки не логируются.
func (e *Endpoint) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if e.allowed(r) {
			next.ServeHTTP(w, r)
			return
		}
		http.Error(w, "forbidden", http.StatusForbidden)
	})
}

func (e *Endpoint) allowed(r *http.Request) bool {
	if want := e.cfg.Token.Reveal(); want != "" {
		got := r.Header.Get("X-Metrics-Token")
		if got == "" {
			if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
				got = strings.TrimPrefix(auth, "Bearer ")
			}
		}
		if subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1 {
			return true
		}
	}
	if len(e.nets) > 0 {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			host = r.RemoteAddr
		}
		if addr, err := netip.ParseAddr(host); err == nil {
			for _, prefix := range e.nets {
				if prefix.Contains(addr) {
					return true
				}
			}
		}
	}
	return false
}

var (
	obsOnce   sync.Once
	activeReg atomic.Pointer[Registry]
)

type moduleKey struct{}

func ensureObservers() {
	obsOnce.Do(func() {
		db.RegisterObserver(dbObserver{})
		cache.RegisterObserver(cacheObserver{})
		httpc.RegisterObserver(httpcObserver{})
		broker.RegisterObserver(brokerObserver{})
	})
}

func currentRegistry(r *Registry) *Registry {
	if r != nil {
		return r
	}
	return activeReg.Load()
}

// Module возвращает stateless-бандл модуля метрик (секция flecta.metrics,
// *Registry, *Endpoint) без глобального реестра компонентов.
func Module() flecta.Component {
	return flecta.Module(
		flecta.Config[Section](flecta.Path("metrics")),
		flecta.Of(func() *Registry {
			reg := NewRegistry()
			activeReg.Store(reg)
			ensureObservers()
			return reg
		}),
		flecta.Of(New),
	)
}

// Enable регистрирует модуль: секцию flecta.metrics, реестр *Registry,
// endpoint *Endpoint и подключает реестр как db.Observer, cache.Observer,
// httpc.Observer и broker.Observer. Идемпотентен до flecta.ResetRegistry.
func Enable() {
	flecta.UseOnce(moduleKey{}, Module())
}

// brokerObserver адаптирует Registry к broker.Observer.
type brokerObserver struct {
	reg *Registry
}

// Observe реализует broker.Observer: счётчик операций по result и histogram
// длительности.
func (o brokerObserver) Observe(ctx context.Context, ev broker.Event) {
	reg := currentRegistry(o.reg)
	if reg == nil {
		return
	}
	result := "ok"
	if ev.Err != nil {
		result = "error"
	}
	reg.Inc(brokerOpsName, brokerOpsHelp, map[string]string{
		"broker": ev.Broker,
		"topic":  ev.Topic,
		"op":     ev.Op,
		"result": result,
	})
	reg.Observe(brokerOpDurName, brokerOpDurHelp, map[string]string{
		"broker": ev.Broker,
		"topic":  ev.Topic,
		"op":     ev.Op,
	}, ev.Duration)
}

// httpcObserver адаптирует Registry к httpc.Observer.
type httpcObserver struct {
	reg *Registry
}

// Observe реализует httpc.Observer.
func (o httpcObserver) Observe(ctx context.Context, ev httpc.Event) {
	reg := currentRegistry(o.reg)
	if reg == nil {
		return
	}
	status := "error"
	if ev.Err == nil {
		status = "ok"
	}
	labels := map[string]string{
		"client": ev.Client,
		"method": ev.Method,
		"status": status,
	}
	reg.Inc(httpClientName, httpClientHelp, labels)
	reg.Observe(httpClientDurName, httpClientDurHelp, map[string]string{
		"client": ev.Client,
		"method": ev.Method,
	}, ev.Duration)
}

// cacheObserver адаптирует Registry к cache.Observer.
type cacheObserver struct {
	reg *Registry
}

// Observe реализует cache.Observer.
func (o cacheObserver) Observe(ctx context.Context, ev cache.Event) {
	reg := currentRegistry(o.reg)
	if reg == nil {
		return
	}
	result := ev.Result
	if ev.Err != nil {
		result = "error"
	}
	if result == "" {
		result = "ok"
	}
	labels := map[string]string{
		"namespace": ev.Namespace,
		"op":        ev.Op,
		"result":    result,
	}
	reg.Inc(cacheRequestsName, cacheRequestsHelp, labels)
	if ev.Op == "load" {
		reg.Observe(cacheLoadName, cacheLoadHelp, map[string]string{
			"namespace": ev.Namespace,
		}, ev.Duration)
	}
}

// dbObserver адаптирует Registry к db.Observer (метрики БД).
type dbObserver struct {
	reg *Registry
}

// Observe реализует db.Observer: латентность и ошибки запросов.
func (o dbObserver) Observe(ctx context.Context, ev db.Event) {
	reg := currentRegistry(o.reg)
	if reg == nil {
		return
	}
	status := "ok"
	if ev.Err != nil {
		status = "error"
	}
	labels := map[string]string{
		"db":     ev.DB,
		"op":     ev.Op,
		"status": status,
	}
	reg.Inc(dbQueriesName, dbQueriesHelp, labels)
	reg.Observe(dbDurationName, dbDurationHelp, map[string]string{
		"db": ev.DB,
		"op": ev.Op,
	}, ev.Duration)
}
