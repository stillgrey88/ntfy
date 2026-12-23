# ntfy Pager — клиентское приложение под Windows (только приём сообщений)

`ntfy-pager.exe` — лёгкое клиентское приложение для Windows, построенное **на исходниках ntfy**
(пакет `heckel.io/ntfy/v2/client`). Оно работает **только на приём** сообщений (режим пейджера):

* подписывается на один или несколько топиков ntfy-сервера (по умолчанию `https://ntfy.sh`);
* показывает **всплывающие уведомления** о каждом входящем сообщении;
* **не имеет возможности написать/отправить сообщение** — отправка (publish) в приложение не включена,
  используется только чтение (`GET .../json`, SSE) из клиентского пакета ntfy.

## Настройки всплывающих уведомлений

| Флаг / параметр конфига      | Значения                          | По умолчанию | Описание                                                                 |
|------------------------------|-----------------------------------|--------------|--------------------------------------------------------------------------|
| `--notify-mode`              | `temp` \| `sticky`                | `temp`       | `temp` — временное уведомление (исчезает само), `sticky` — висит **до закрытия пользователем** |
| `--notify-duration`          | секунды (только для `temp`)       | `10`         | Время показа временного уведомления                                      |
| `--notify-topmost`           | `true` \| `false`                 | `true`       | Показывать окно **поверх всех окон**                                     |

Все три настройки можно менять в GUI прямо во время работы приложения — они сохраняются
в `%APPDATA%\ntfy\pager.yml`.

## Запуск

```bat
:: Один или несколько топиков (короткие имена раскрываются через base-url)
ntfy-pager.exe --topic mytopic --topic home.lan/backups

:: Свой сервер, фильтры и настройки уведомлений
ntfy-pager.exe --base-url https://ntfy.example.com --topic secret ^
    --user phil:mypass --since 1h --priority high ^
    --notify-mode sticky --notify-topmost true

:: Конфиг-файл (по умолчанию ищется %APPDATA%\ntfy\pager.yml)
ntfy-pager.exe --config pager.yml
```

Пример `pager.yml`:

```yaml
base-url: https://ntfy.sh
topics: [mytopic, home.lan/backups]
# user: phil:mypass     # либо token: ...
since: all
filter-priority: high   # показывать только priority >= high (min/low/default/high/urgent или число)
notify:
  mode: temp            # temp = временное, sticky = до закрытия
  duration: 10          # секунд для temp
  topmost: true         # поверх всех окон
```

Без аргументов приложение откроется с топиком из конфига, плюс окно настроек.

## Сборка под Windows (из этого репозитория)

```bash
cd ntfy
go build -trimpath -ldflags "-s -w -H windowsgui" -o dist/ntfy-pager.exe ./pager
```

`-H windowsgui` убирает консольное окно (приложение чисто GUI). Для отладки соберите без него —
в консоли будет видно лог подключения.

Кросс-компиляция из Linux:

```bash
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "-s -w -H windowsgui" -o dist/ntfy-pager.exe ./pager
```

(Пакет `client` зависит только от чистого Go, поэтому CGO для пейджера не нужен.)

## Архитектура

* `pager/main.go` — точка входа, флаги, цикл пересоединения, диспетчер очереди уведомлений
* `pager/config.go` — YAML-конфиг (`%APPDATA%\ntfy\pager.yml`)
* `pager/notify_windows.go` — реализация всплывающих окон на Win32 API (`golang.org/x/sys/windows`):
  layered per-pixel-alpha окно в правом нижнем углу экрана, `HWND_TOPMOST`, автоскрытие по таймеру
  либо «до закрытия», кнопка «Закрыть» и клик по сообщению (открывает `click`-URL, если задан)
* `pager/notify_other.go` — заглушка (log-only) для проверки типов с других платформ
* `pager/settings_windows.go` — GUI настроек (Win32 common controls: топики, сервер, режим/длительность/topmost)
* `pager/dialog.go`, `pager/icon.go` — кроссплатформенные части (окно ввода текста, иконка)

Используемые исходники ntfy: `client.Client` (SSE-подписка, автопереподключение),
`client.Config` (default-host), `client.WithSince/WithBasicAuth/WithBearerAuth/WithFilter`,
структура `client.Message`.
