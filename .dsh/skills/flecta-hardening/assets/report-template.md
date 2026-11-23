# Flecta — отчёт о качестве и безопасности фреймворка

**Дата:** <YYYY-MM-DD HH:mm>  **Режим:** analyze | audit | fix | test | bench | release | full
**Код:** `D:\go\flecta`  **Go:** <1.27.x>  **Модулей go.work:** <N>  **Каталог:** `.research/audits/<ts>/`

## 1. Резюме (1 экран)

- **Можно ли отдавать фреймворк:** ДА / НЕТ / ДА с условиями.
- **Блокеры:** <ID: кратко>.
- **Исправлено:** N (Critical X, High Y, Medium Z).
- **Остаточный риск:** <top-3>.
- **Качество:** tests <ok/fail>, fuzz <N целей/smoke>, bench <регрессий нет/есть>, docs <sync/рассинхрон>.

## 2. Снимок

| Параметр | Значение |
|---|---|
| Go | |
| Модулей в go.work | |
| Zero-dep core | да/нет |
| Git / LICENSE / CI | |
| Test/Bench/Fuzz файлов | |
| Изменённые с прошлого аудита модули | |

## 3. Пройденные фазы

| Фаза | Что сделано | Статус |
|---|---|---|
| A1 инварианты | zero-dep, workspace, go.sum | |
| A2 зависимости | govulncheck по модулям | |
| A3 web security | `02-web-security.md` | |
| A4 auth security | `03-auth-security.md` | |
| A5 прочие модули | httpc/db/qb/brokers/grpc/config/log/cli | |
| A6 регрессии/расхождения | сверка с SECURITY_AUDIT.md, docs↔код | |
| A7 сканы | security-scan raw/ | |

## 4. Находки

### Critical
| ID | Module | File:Line | Инвариант | Мискьюз/Impact | Evidence | Fix | Breaking? | Status |
|---|---|---|---|---|---|---|---|---|

### High
<аналогично>

### Medium / Low
<аналогично, кратко>

## 5. Исправлено

| ID | Файл | Тест | Класс изменения | Повторный скан |
|---|---|---|---|---|

## 6. Остаточный риск / Accepted

| ID | Почему не исправлено | Residual risk | Условие эксплуатации | Владелец |
|---|---|---|---|---|

## 7. Качество

- **Тесты:** `test-suite.ps1` — PASS/FAIL по модулям; покрытие проблемных пакетов (db/mongo, inbox/outbox, cmd).
- **Fuzz:** цели добавлены (список), smoke-прогон — результат; падений нет.
- **Bench:** baseline/after (benchstat), регрессии/улучшения; бюджеты allocs/op.
- **API/docs:** breaking changes перечислены; `docs/modules.md` синхронизирован с `go.work`; CHANGELOG/README обновлены.

## 8. Как повторить

```powershell
$Skill = 'D:\go\flecta\.dsh\skills\flecta-hardening'
powershell -NoProfile -ExecutionPolicy Bypass -File "$Skill\scripts\doctor.ps1" -Root D:\go\flecta
powershell -NoProfile -ExecutionPolicy Bypass -File "$Skill\scripts\security-scan.ps1" -Root D:\go\flecta
powershell -NoProfile -ExecutionPolicy Bypass -File "$Skill\scripts\test-suite.ps1" -Root D:\go\flecta -Race
powershell -NoProfile -ExecutionPolicy Bypass -File "$Skill\scripts\bench-baseline.ps1" -Root D:\go\flecta -Label after
```

## 9. Приложения

- `raw/` — сырые выводы сканеров (govulncheck/gosec/staticcheck/gitleaks/trivy/semgrep).
- `FINDINGS.csv` — реестр находок.
- `SUMMARY.md` — сводка инструментов.
- `tests/` — логи test-suite.
- `RELEASE-GATE.md` — релизный гейт.

---
*Секреты замаскированы. Тестовые приложения/примеры не атаковались; активных DAST-проверок не выполнялось (фреймворк — библиотека).*
