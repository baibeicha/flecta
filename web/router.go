package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"sync"
)

// Middleware — stdlib-совместимый middleware.
type Middleware func(http.Handler) http.Handler

// Идентификаторы встроенных middleware.
const (
	MWRecover   = "recover"
	MWRequestID = "request-id"
	MWAccessLog = "access-log"
	MWScope     = "scope"
	MWAuth      = "auth"
)

// Routable — компонент, регистрирующий маршруты.
type Routable interface {
	Routes(*Router)
}

type mwEntry struct {
	id string
	mw Middleware
}

// Route — зарегистрированный маршрут.
type Route struct {
	Method  string
	Pattern string
	Name    string
	Site    string

	segments []segment
	spec     *handlerSpec
	mws      []Middleware
}

// Spec возвращает проверенную сигнатуру хендлера.
func (r *Route) Spec() *handlerSpec { return r.spec }

// InType возвращает тип входной структуры (nil, если её нет).
func (r *Route) InType() reflect.Type {
	if r.spec == nil {
		return nil
	}
	return r.spec.in
}

// OutType возвращает тип результата (nil, если хендлер возвращает только error).
func (r *Route) OutType() reflect.Type {
	if r.spec == nil {
		return nil
	}
	return r.spec.out
}

type segment struct {
	lit   string
	param string
	wild  bool
}

type node struct {
	static   map[string]*node
	param    *node
	wildcard *node

	paramName string
	wildName  string
	route     *Route
	owner     *Route
}

// Param — параметр пути.
type Param struct {
	Name  string
	Value string
}

// Params — параметры текущего запроса.
type Params []Param

// Get возвращает значение параметра.
func (p Params) Get(name string) string {
	for _, param := range p {
		if param.Name == name {
			return param.Value
		}
	}
	return ""
}

type paramsKey struct{}

type routePatternKey struct{}

// RoutePattern возвращает шаблон сматченного маршрута (например "/users/{id}").
func RoutePattern(ctx context.Context) string {
	p, _ := ctx.Value(routePatternKey{}).(string)
	return p
}

// ParamsFrom достаёт параметры маршрута из контекста запроса.
func ParamsFrom(ctx context.Context) Params {
	if v, ok := ctx.Value(paramsKey{}).(*Params); ok {
		return *v
	}
	return nil
}

// RouteError — ошибка регистрации маршрута.
type RouteError struct {
	Method  string
	Pattern string
	Site    string
	Err     error
}

func (e *RouteError) Error() string {
	site := e.Site
	if site == "" {
		site = "unknown"
	}
	return fmt.Sprintf("web: %s %s: %v (%s)", e.Method, e.Pattern, e.Err, site)
}

func (e *RouteError) Unwrap() error { return e.Err }

// Router — trie-роутер по HTTP-методам с группой, middleware и параметрами пути.
type Router struct {
	parent   *Router
	prefix   string
	groupMws []Middleware

	mws      []mwEntry
	routes   []*Route
	trees    map[string]*node
	handlers map[*Route]http.Handler
	errs     []error
	frozen   bool

	paramsPool sync.Pool

	// upload — ограничения загрузки файлов, фиксируются при Freeze.
	upload UploadConfig

	errMapper  ErrorMapper
	notFound   http.Handler
	notAllowed func(w http.ResponseWriter, r *http.Request, allowed []string)

	notFoundChain         http.Handler
	methodNotAllowedChain http.Handler
}

type allowedKey struct{}

// NewRouter создаёт корневой роутер.
func NewRouter() *Router {
	r := &Router{
		upload: DefaultUploadConfig(),
		trees:  map[string]*node{},
		notFound: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "not found", http.StatusNotFound)
		}),
		notAllowed: func(w http.ResponseWriter, _ *http.Request, allowed []string) {
			w.Header().Set("Allow", strings.Join(allowed, ", "))
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		},
	}
	r.paramsPool.New = func() any {
		var p Params
		return &p
	}
	return r
}

func (r *Router) root() *Router {
	if r.parent != nil {
		return r.parent.root()
	}
	return r
}

// Group создаёт подроутер с префиксом и middleware.
func (r *Router) Group(prefix string, mw ...Middleware) *Router {
	return &Router{
		parent:   r,
		prefix:   joinPath(r.prefix, prefix),
		groupMws: append(append([]Middleware{}, r.groupMws...), mw...),
	}
}

// GET регистрирует обработчик GET.
func (r *Router) GET(pattern string, h any, mw ...Middleware) {
	r.add(http.MethodGet, pattern, h, callerSite(2), mw)
}

// POST регистрирует обработчик POST.
func (r *Router) POST(pattern string, h any, mw ...Middleware) {
	r.add(http.MethodPost, pattern, h, callerSite(2), mw)
}

// PUT регистрирует обработчик PUT.
func (r *Router) PUT(pattern string, h any, mw ...Middleware) {
	r.add(http.MethodPut, pattern, h, callerSite(2), mw)
}

// PATCH регистрирует обработчик PATCH.
func (r *Router) PATCH(pattern string, h any, mw ...Middleware) {
	r.add(http.MethodPatch, pattern, h, callerSite(2), mw)
}

// DELETE регистрирует обработчик DELETE.
func (r *Router) DELETE(pattern string, h any, mw ...Middleware) {
	r.add(http.MethodDelete, pattern, h, callerSite(2), mw)
}

// HEAD регистрирует обработчик HEAD.
func (r *Router) HEAD(pattern string, h any, mw ...Middleware) {
	r.add(http.MethodHead, pattern, h, callerSite(2), mw)
}

// OPTIONS регистрирует обработчик OPTIONS.
func (r *Router) OPTIONS(pattern string, h any, mw ...Middleware) {
	r.add(http.MethodOptions, pattern, h, callerSite(2), mw)
}

// Handle регистрирует обработчик произвольного метода.
func (r *Router) Handle(method, pattern string, h any, mw ...Middleware) {
	r.add(method, pattern, h, callerSite(2), mw)
}

// Static раздаёт статические файлы из каталога dir по префиксу prefix.
//
// Путь запроса очищается, поэтому ".." не выводит за пределы dir; кроме того,
// символические ссылки не отдаются вовсе (ни файл, ни каталог в пути — см.
// staticFS), так что ссылка внутри dir не раскрывает файлы снаружи. Листинг
// каталогов выключен: каталог без index.html отвечает 404. Ответы получают
// Cache-Control: no-cache и X-Content-Type-Options: nosniff. Запрос самого
// префикса без завершающего слэша перенаправляется на prefix/, иначе
// относительные ссылки в index.html указывали бы мимо.
func (r *Router) StaticE(prefix, dir string) error {
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("web: static dir %q: %w", dir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("web: static dir %q is not a directory", dir)
	}
	mount := "/" + strings.Trim(prefix, "/")
	fs := staticHeaders(http.FileServerFS(newStaticFS(dir)))

	if mount == "/" {
		h := Raw(fs)
		r.GET("/", h)
		r.GET("/{file...}", h)
		return nil
	}

	sub := http.StripPrefix(mount, fs)
	r.GET(mount+"/{file...}", Raw(sub))
	r.GET(mount, Raw(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if strings.HasSuffix(req.URL.Path, "/") {
			sub.ServeHTTP(w, req)
			return
		}
		target := *req.URL
		target.Path = mount + "/"
		http.Redirect(w, req, target.String(), http.StatusMovedPermanently)
	})))
	return nil
}

// Static — как StaticE, но паникует при ошибке: отсутствующий каталог — это
// ошибка конфигурации на старте, а не молчаливые 404 в проде.
func (r *Router) Static(prefix, dir string) {
	if err := r.StaticE(prefix, dir); err != nil {
		panic(err)
	}
}

func (r *Router) add(method, pattern string, h any, site string, mw []Middleware) {
	root := r.root()
	if root.frozen {
		root.errs = append(root.errs, &RouteError{Method: method, Pattern: pattern, Site: site, Err: errors.New("router is frozen")})
		return
	}

	full := joinPath(r.prefix, pattern)
	segs, err := parsePattern(full)
	if err != nil {
		root.errs = append(root.errs, &RouteError{Method: method, Pattern: full, Site: site, Err: err})
		return
	}
	spec, err := compileHandler(h)
	if err != nil {
		root.errs = append(root.errs, &RouteError{Method: method, Pattern: full, Site: site, Err: err})
		return
	}
	if spec.in != nil {
		if err := validateInputType(spec.in.Elem()); err != nil {
			root.errs = append(root.errs, &RouteError{Method: method, Pattern: full, Site: site, Err: err})
			return
		}
	}

	rt := &Route{
		Method:   method,
		Pattern:  full,
		Name:     spec.name,
		Site:     site,
		segments: segs,
		spec:     spec,
		mws:      append(append([]Middleware{}, r.groupMws...), mw...),
	}
	if err := root.insert(rt); err != nil {
		root.errs = append(root.errs, &RouteError{Method: method, Pattern: full, Site: site, Err: err})
		return
	}
	root.routes = append(root.routes, rt)
}

func (r *Router) insert(rt *Route) error {
	if r.trees[rt.Method] == nil {
		r.trees[rt.Method] = &node{}
	}
	n := r.trees[rt.Method]

	for i, seg := range rt.segments {
		switch {
		case seg.wild:
			if i != len(rt.segments)-1 {
				return errors.New("catch-all must be the last segment")
			}
			if n.wildcard == nil {
				n.wildcard = &node{wildName: seg.param, owner: rt}
			} else if n.wildcard.wildName != seg.param {
				return fmt.Errorf("catch-all {%s...} conflicts with {%s...} at %s",
					seg.param, n.wildcard.wildName, nodeSite(n.wildcard))
			}
			n = n.wildcard

		case seg.param != "":
			if n.param == nil {
				n.param = &node{paramName: seg.param, owner: rt}
			} else if n.param.paramName != seg.param {
				return fmt.Errorf("parameter {%s} conflicts with {%s} at %s",
					seg.param, n.param.paramName, nodeSite(n.param))
			}
			n = n.param

		default:
			if n.static == nil {
				n.static = map[string]*node{}
			}
			child := n.static[seg.lit]
			if child == nil {
				child = &node{owner: rt}
				n.static[seg.lit] = child
			}
			n = child
		}
	}

	if n.route != nil {
		return fmt.Errorf("duplicate route, already registered at %s", n.route.Site)
	}
	n.route = rt
	return nil
}

func nodeSite(n *node) string {
	if n.owner != nil && n.owner.Site != "" {
		return n.owner.Site
	}
	return "unknown"
}

// RegisterMiddleware добавляет middleware с заданным идентификатором в конец
// глобальной цепочки. Используется сервером для встроенных обработчиков.
func (r *Router) RegisterMiddleware(id string, mw Middleware) {
	root := r.root()
	root.mws = append(root.mws, mwEntry{id: id, mw: mw})
}

// Use добавляет middleware: на корне — глобально, на группе — для её маршрутов.
func (r *Router) Use(mw ...Middleware) {
	if r.parent != nil {
		r.groupMws = append(r.groupMws, mw...)
		return
	}
	for _, m := range mw {
		r.mws = append(r.mws, mwEntry{id: fmt.Sprintf("user-%d", len(r.mws)), mw: m})
	}
}

// UseBefore вставляет middleware перед элементом с идентификатором id.
func (r *Router) UseBefore(id string, mw ...Middleware) { r.insertMw(id, true, mw) }

// UseAfter вставляет middleware после элемента с идентификатором id.
func (r *Router) UseAfter(id string, mw ...Middleware) { r.insertMw(id, false, mw) }

// RegisterMiddlewareAfter вставляет middleware с заданным id после target.
func (r *Router) RegisterMiddlewareAfter(target, id string, mw Middleware) {
	r.insertMwNamed(target, false, id, mw)
}

// RegisterMiddlewareBefore вставляет middleware с заданным id перед target.
func (r *Router) RegisterMiddlewareBefore(target, id string, mw Middleware) {
	r.insertMwNamed(target, true, id, mw)
}

func (r *Router) insertMwNamed(target string, before bool, id string, mw Middleware) {
	root := r.root()
	idx := -1
	for i, e := range root.mws {
		if e.id == target {
			idx = i
			break
		}
	}
	if idx < 0 {
		root.errs = append(root.errs, fmt.Errorf("web: middleware %q not found", target))
		return
	}
	pos := idx
	if !before {
		pos = idx + 1
	}
	out := make([]mwEntry, 0, len(root.mws)+1)
	out = append(out, root.mws[:pos]...)
	out = append(out, mwEntry{id: id, mw: mw})
	out = append(out, root.mws[pos:]...)
	root.mws = out
}

func (r *Router) insertMw(id string, before bool, mw []Middleware) {
	root := r.root()
	idx := -1
	for i, e := range root.mws {
		if e.id == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		root.errs = append(root.errs, fmt.Errorf("web: middleware %q not found", id))
		return
	}
	pos := idx
	if !before {
		pos = idx + 1
	}
	entries := make([]mwEntry, 0, len(mw))
	for i, m := range mw {
		entries = append(entries, mwEntry{id: fmt.Sprintf("%s+%d", id, i), mw: m})
	}
	out := make([]mwEntry, 0, len(root.mws)+len(entries))
	out = append(out, root.mws[:pos]...)
	out = append(out, entries...)
	out = append(out, root.mws[pos:]...)
	root.mws = out
}

// Replace заменяет middleware с данным идентификатором.
func (r *Router) Replace(id string, mw Middleware) {
	root := r.root()
	for i, e := range root.mws {
		if e.id == id {
			root.mws[i].mw = mw
			return
		}
	}
	root.errs = append(root.errs, fmt.Errorf("web: middleware %q not found", id))
}

// Middlewares возвращает идентификаторы глобальной цепочки.
func (r *Router) Middlewares() []string {
	root := r.root()
	out := make([]string, 0, len(root.mws))
	for _, e := range root.mws {
		out = append(out, e.id)
	}
	return out
}

// HasMiddleware сообщает, есть ли middleware с данным идентификатором.
func (r *Router) HasMiddleware(id string) bool {
	for _, e := range r.root().mws {
		if e.id == id {
			return true
		}
	}
	return false
}

// Routes возвращает зарегистрированные маршруты в порядке регистрации.
func (r *Router) Routes() []*Route {
	root := r.root()
	return append([]*Route(nil), root.routes...)
}

// SetNotFound подменяет обработчик 404.
func (r *Router) SetNotFound(h http.Handler) { r.root().notFound = h }

// SetMethodNotAllowed подменяет обработчик 405.
func (r *Router) SetMethodNotAllowed(h func(w http.ResponseWriter, req *http.Request, allowed []string)) {
	r.root().notAllowed = h
}

// SetUploadConfig задаёт ограничения загрузки файлов (размер, Content-Type).
// Должен вызываться до Freeze/FreezeDefault: значения фиксируются при сборке
// цепочек; по умолчанию действует DefaultUploadConfig.
func (r *Router) SetUploadConfig(cfg UploadConfig) {
	r.root().upload = cfg
}

// Freeze собирает цепочки middleware и фиксирует роутер.
func (r *Router) Freeze(dispatch func(*Route) http.Handler) error {
	root := r.root()
	if root.frozen {
		return errors.Join(root.errs...)
	}
	root.frozen = true
	root.handlers = make(map[*Route]http.Handler, len(root.routes))

	for _, rt := range root.routes {
		h := dispatch(rt)
		for i := len(rt.mws) - 1; i >= 0; i-- {
			h = rt.mws[i](h)
		}
		for i := len(root.mws) - 1; i >= 0; i-- {
			h = root.mws[i].mw(h)
		}
		root.handlers[rt] = h
	}

	// Глобальные middleware должны видеть и 404/405 (CORS preflight, access-log).
	root.notFoundChain = wrapMiddleware(root.mws, root.notFound)
	root.methodNotAllowedChain = wrapMiddleware(root.mws, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		allowed, _ := r.Context().Value(allowedKey{}).([]string)
		root.notAllowed(w, r, allowed)
	}))

	return errors.Join(root.errs...)
}

func wrapMiddleware(mws []mwEntry, h http.Handler) http.Handler {
	for i := len(mws) - 1; i >= 0; i-- {
		h = mws[i].mw(h)
	}
	return h
}

// SetErrorMapper задаёт преобразование ошибок хендлеров в HTTP-ответы.
func (r *Router) SetErrorMapper(m ErrorMapper) { r.root().errMapper = m }

// FreezeDefault собирает цепочки со стандартным диспетчером (биндинг + ответы).
func (r *Router) FreezeDefault() error {
	root := r.root()
	mapper := root.errMapper
	if mapper == nil {
		mapper = DefaultErrorMapper
	}
	uploads := root.upload
	return r.Freeze(func(rt *Route) http.Handler { return dispatchRoute(rt, mapper, uploads) })
}

// ServeHTTP матчит маршрут и вызывает цепочку.
func (r *Router) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	root := r.root()
	if len(root.errs) > 0 {
		http.Error(w, "web: router is misconfigured", http.StatusInternalServerError)
		return
	}
	if root.handlers == nil {
		http.Error(w, "web: router is not frozen", http.StatusInternalServerError)
		return
	}

	params := root.paramsPool.Get().(*Params)
	*params = (*params)[:0]
	defer func() {
		*params = (*params)[:0]
		root.paramsPool.Put(params)
	}()

	segs := splitPath(req.URL.Path)
	for _, seg := range segs {
		if seg == ".." {
			// URL.Path уже раскодирован net/http, поэтому %2e%2e тоже
			// попадает сюда. Traversal не должен доходить до роутера.
			http.Error(w, "invalid path", http.StatusBadRequest)
			return
		}
	}
	rt := root.match(req.Method, segs, params)
	if rt == nil && req.Method == http.MethodHead {
		rt = root.match(http.MethodGet, segs, params)
	}
	if rt == nil {
		if allowed := root.allowed(req.Method, segs); len(allowed) > 0 {
			req = req.WithContext(context.WithValue(req.Context(), allowedKey{}, allowed))
			root.methodNotAllowedChain.ServeHTTP(w, req)
			return
		}
		root.notFoundChain.ServeHTTP(w, req)
		return
	}

	h := root.handlers[rt]
	if h == nil {
		http.Error(w, "web: handler is not built", http.StatusInternalServerError)
		return
	}
	ctx := context.WithValue(req.Context(), paramsKey{}, params)
	ctx = context.WithValue(ctx, routePatternKey{}, rt.Pattern)
	h.ServeHTTP(w, req.WithContext(ctx))
}

func (r *Router) match(method string, segs []string, params *Params) *Route {
	root := r.trees[method]
	if root == nil {
		return nil
	}
	return matchNode(root, segs, 0, params)
}

func matchNode(n *node, segs []string, i int, params *Params) *Route {
	if i == len(segs) {
		return n.route
	}
	seg := segs[i]

	if child, ok := n.static[seg]; ok {
		if rt := matchNode(child, segs, i+1, params); rt != nil {
			return rt
		}
	}
	if n.param != nil {
		saved := len(*params)
		*params = append(*params, Param{Name: n.param.paramName, Value: seg})
		if rt := matchNode(n.param, segs, i+1, params); rt != nil {
			return rt
		}
		*params = (*params)[:saved]
	}
	if n.wildcard != nil && n.wildcard.route != nil {
		*params = append(*params, Param{Name: n.wildcard.wildName, Value: strings.Join(segs[i:], "/")})
		return n.wildcard.route
	}
	return nil
}

func (r *Router) allowed(method string, segs []string) []string {
	var (
		params Params
		out    []string
	)
	for m := range r.trees {
		if m == method {
			continue
		}
		params = params[:0]
		if r.match(m, segs, &params) == nil {
			continue
		}
		out = append(out, m)
		if m == http.MethodGet {
			out = append(out, http.MethodHead)
		}
	}
	if method == http.MethodHead {
		params = params[:0]
		if r.match(http.MethodGet, segs, &params) != nil {
			out = append(out, http.MethodGet)
		}
	}
	sort.Strings(out)
	return out
}

func parsePattern(p string) ([]segment, error) {
	if p == "" || p[0] != '/' {
		return nil, fmt.Errorf("pattern must start with %q: %q", "/", p)
	}
	trimmed := strings.Trim(p, "/")
	if trimmed == "" {
		return nil, nil
	}
	parts := strings.Split(trimmed, "/")
	segs := make([]segment, 0, len(parts))
	for i, part := range parts {
		if part == "" {
			return nil, fmt.Errorf("empty segment in %q", p)
		}
		if strings.HasPrefix(part, "{") && strings.HasSuffix(part, "}") {
			name := part[1 : len(part)-1]
			wild := strings.HasSuffix(name, "...")
			if wild {
				if i != len(parts)-1 {
					return nil, fmt.Errorf("catch-all must be the last segment in %q", p)
				}
				name = strings.TrimSuffix(name, "...")
			}
			if name == "" {
				return nil, fmt.Errorf("empty parameter name in %q", p)
			}
			segs = append(segs, segment{param: name, wild: wild})
			continue
		}
		if strings.ContainsAny(part, "{}") {
			return nil, fmt.Errorf("malformed segment %q in %q", part, p)
		}
		segs = append(segs, segment{lit: part})
	}
	return segs, nil
}

func splitPath(p string) []string {
	p = strings.Trim(p, "/")
	if p == "" {
		return nil
	}
	return strings.Split(p, "/")
}

func joinPath(prefix, p string) string {
	switch {
	case prefix == "" && p == "":
		return "/"
	case prefix == "":
		if p[0] != '/' {
			return "/" + p
		}
		return p
	case p == "" || p == "/":
		return prefix
	default:
		return strings.TrimSuffix(prefix, "/") + "/" + strings.TrimPrefix(p, "/")
	}
}

func callerSite(skip int) string {
	_, file, line, ok := runtime.Caller(skip)
	if !ok {
		return ""
	}
	if i := strings.LastIndexAny(file, `/\`); i >= 0 {
		file = file[i+1:]
	}
	return fmt.Sprintf("%s:%d", file, line)
}
