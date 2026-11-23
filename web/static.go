package web

import (
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// staticFS — fs.FS поверх каталога dir, который не отдаёт символические ссылки
// и каталоги без index.html: ни конечный файл, ни любой промежуточный каталог не
// может быть симлинком. Так ссылка внутри dir не выводит раздачу за его
// пределы, даже если она указывает на файл снаружи.
type staticFS struct {
	root string
	fsys fs.FS
}

// newStaticFS создаёт файловую систему для раздачи статики из dir.
func newStaticFS(dir string) staticFS {
	abs, err := filepath.Abs(dir)
	if err != nil {
		abs = filepath.Clean(dir)
	}
	// os.DirFS тоже получает абсолютный путь: проверка и открытие файла не
	// должны зависеть от смены рабочего каталога процесса.
	return staticFS{root: abs, fsys: os.DirFS(abs)}
}

// Open открывает файл, если в пути нет символических ссылок. Симлинк
// маскируется под отсутствующий файл (404), чтобы не раскрывать структуру
// каталогов.
//
// Каталог отдаётся только при наличии index.html: листинг каталогов выключен,
// и запрос каталога без индекса получает 404.
func (s staticFS) Open(name string) (fs.File, error) {
	rel := staticRel(name)
	if s.hasSymlink(rel) {
		return nil, fs.ErrNotExist
	}

	openName := rel
	if openName == "" {
		openName = "."
	}
	f, err := s.fsys.Open(openName)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if info.IsDir() && !s.hasIndex(rel) {
		_ = f.Close()
		return nil, fs.ErrNotExist
	}
	return f, nil
}

// staticRel приводит имя из http.FileServer к относительному пути внутри dir
// ("" для корня).
func staticRel(name string) string {
	return strings.TrimPrefix(path.Clean("/"+name), "/")
}

// hasIndex сообщает, есть ли в каталоге rel файл index.html.
func (s staticFS) hasIndex(rel string) bool {
	info, err := fs.Stat(s.fsys, path.Join(rel, "index.html"))
	return err == nil && !info.IsDir()
}

// hasSymlink проверяет каждый компонент запрошенного пути. Отсутствующие
// компоненты не считаются ссылками: пусть FileServer вернёт обычный 404.
func (s staticFS) hasSymlink(rel string) bool {
	if rel == "" {
		return false
	}
	cur := s.root
	for _, part := range strings.Split(rel, "/") {
		if part == "" {
			continue
		}
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		if err != nil {
			return false
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return true
		}
	}
	return false
}

// staticHeaders выставляет заголовки статики: запрет кэширования (файл может
// измениться без смены URL) и запрет MIME-sniffing.
func staticHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-cache")
		h.Set("X-Content-Type-Options", "nosniff")
		next.ServeHTTP(w, r)
	})
}
