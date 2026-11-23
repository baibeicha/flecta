package web

import (
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"
)

// DefaultMaxUploadBytes — предел размера одного загружаемого файла по
// умолчанию: 32 МиБ. Используется, если HTTPSection.MaxUploadBytes не задан.
const DefaultMaxUploadBytes int64 = 32 << 20

// DefaultMaxUploadFiles — максимальное число файлов в одной multipart-форме
// по умолчанию. Используется, если HTTPSection.MaxUploadFiles не задан.
const DefaultMaxUploadFiles = 10

// maxUploadNameLen — максимальная длина имени файла в байтах.
const maxUploadNameLen = 255

// Upload — загруженный файл multipart/form-data.
type Upload struct {
	// Filename — имя файла от клиента, приведённое к безопасному виду:
	// только базовое имя (без каталогов), без управляющих символов, не длиннее
	// 255 байт. Исходное значение доступно в Header().Filename и не должно
	// попадать в filepath.Join без собственной проверки.
	Filename    string
	Size        int64
	ContentType string

	hdr *multipart.FileHeader
}

// Open открывает содержимое файла.
func (u *Upload) Open() (multipart.File, error) {
	if u == nil || u.hdr == nil {
		return nil, errors.New("web: empty upload")
	}
	return u.hdr.Open()
}

// ReadAll читает файл целиком.
func (u *Upload) ReadAll() ([]byte, error) {
	f, err := u.Open()
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

// Header возвращает исходный заголовок файла.
func (u *Upload) Header() *multipart.FileHeader {
	if u == nil {
		return nil
	}
	return u.hdr
}

// SafeName возвращает имя файла, пригодное для использования как базовое имя
// (например, для os.Create в каталоге загрузок): без каталогов и управляющих
// символов, не длиннее 255 байт. Для Upload, полученных привязкой запроса,
// совпадает с Filename; для вручную созданных значений — очищает их.
func (u *Upload) SafeName() string {
	if u == nil {
		return ""
	}
	return sanitizeFilename(u.Filename)
}

func newUpload(h *multipart.FileHeader) *Upload {
	return &Upload{
		Filename:    sanitizeFilename(h.Filename),
		Size:        h.Size,
		ContentType: h.Header.Get("Content-Type"),
		hdr:         h,
	}
}

// UploadConfig — ограничения на загружаемые файлы.
type UploadConfig struct {
	// MaxBytes — максимальный размер одного файла в байтах; 0 — без предела.
	MaxBytes int64
	// MaxFiles — максимальное число файлов во всей форме; 0 — без предела.
	// Превышение — 400 Bad Request.
	MaxFiles int
	// AllowedTypes — необязательный белый список Content-Type (сравнение без
	// учёта регистра, параметры вида "; charset=utf-8" игнорируются).
	// Пустой список — разрешён любой тип.
	AllowedTypes []string
}

// DefaultUploadConfig возвращает ограничения по умолчанию: не больше
// DefaultMaxUploadFiles файлов и DefaultMaxUploadBytes на файл, тип не
// проверяется.
func DefaultUploadConfig() UploadConfig {
	return UploadConfig{MaxBytes: DefaultMaxUploadBytes, MaxFiles: DefaultMaxUploadFiles}
}

// uploadError — ошибка загрузки вместе с HTTP-статусом ответа.
type uploadError struct {
	status  int
	message string
}

func (e *uploadError) Error() string { return e.message }

// check проверяет форму: число файлов (400), затем размеры (413), затем типы
// (415). Порядок проходов фиксирован, чтобы ответ не зависел от порядка
// частей формы.
func (c UploadConfig) check(form *multipart.Form) error {
	if form == nil {
		return nil
	}
	total := 0
	for _, files := range form.File {
		total += len(files)
	}
	if c.MaxFiles > 0 && total > c.MaxFiles {
		return &uploadError{
			status:  http.StatusBadRequest,
			message: "too many files",
		}
	}
	if c.MaxBytes > 0 {
		for _, files := range form.File {
			for _, h := range files {
				if h.Size > c.MaxBytes {
					return &uploadError{
						status:  http.StatusRequestEntityTooLarge,
						message: "file too large",
					}
				}
			}
		}
	}
	if len(c.AllowedTypes) == 0 {
		return nil
	}

	allowed := make(map[string]struct{}, len(c.AllowedTypes))
	for _, raw := range c.AllowedTypes {
		if mt := normalizeMediaType(raw); mt != "" {
			allowed[mt] = struct{}{}
		}
	}
	if len(allowed) == 0 {
		return nil
	}
	for _, files := range form.File {
		for _, h := range files {
			if _, ok := allowed[normalizeMediaType(h.Header.Get("Content-Type"))]; !ok {
				return &uploadError{
					status:  http.StatusUnsupportedMediaType,
					message: "unsupported file type",
				}
			}
		}
	}
	return nil
}

// sanitizeFilename приводит клиентское имя файла к безопасному виду: оставляет
// только базовое имя (без каталогов и обратных слэшей), удаляет управляющие
// символы и обрезает длину до 255 байт по границе UTF-8.
func sanitizeFilename(name string) string {
	cleaned := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, name)

	// mime/multipart уже применяет filepath.Base, но на Unix обратный слэш
	// разделителем не считается, поэтому нормализуем оба вида.
	cleaned = path.Base(strings.ReplaceAll(cleaned, `\`, "/"))
	switch cleaned {
	case "", ".", "..", "/":
		return ""
	}
	if len(cleaned) > maxUploadNameLen {
		cut := maxUploadNameLen
		for cut > 0 && !utf8.RuneStart(cleaned[cut]) {
			cut--
		}
		cleaned = cleaned[:cut]
	}
	return cleaned
}

// normalizeMediaType приводит Content-Type к нижнему регистру без параметров.
func normalizeMediaType(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return ""
	}
	if mt, _, err := mime.ParseMediaType(v); err == nil {
		return strings.ToLower(mt)
	}
	if i := strings.IndexByte(v, ';'); i >= 0 {
		v = v[:i]
	}
	return strings.ToLower(strings.TrimSpace(v))
}
