# Изображения через codex-lb из Go

Пакет `github.com/Dirard/codex-lb/sdk/go/images` работает на Go 1.27.5+ и зависит только от стандартной библиотеки. Установите его из каталога приложения с файлом `go.mod`.

```sh
go get github.com/Dirard/codex-lb/sdk/go/images@v0.1.0
```

Для локальной разработки с исходниками в соседнем каталоге можно указать путь к модулю.

```sh
go mod edit -replace github.com/Dirard/codex-lb/sdk/go=../codex-lb/sdk/go
go get github.com/Dirard/codex-lb/sdk/go/images@v0.1.0
```

В примере `CODEX_LB_URL` содержит адрес вида `https://host/v1` или `https://host/backend-api/codex`. Для адреса без пути SDK добавит `/v1`. Поместите ключ codex-lb в `CODEX_LB_API_KEY`. Подойдёт ключ с доступом только к изображениям.

## Одна иллюстрация

`Draw` создаёт картинку по тексту. Если передать `Images: [][]byte{base, reference}` и при необходимости `Mask: mask`, он выберет редактирование. Все файлы передаются в виде байтов. По умолчанию клиент запрашивает `gpt-image-2`, качество `medium` и до трёх черновиков. Нумерация в `OnFrame` начинается с единицы.

```go
package main

import (
    "context"
    "fmt"
    "log"
    "os"

    "github.com/Dirard/codex-lb/sdk/go/images"
)

func main() {
    c, err := images.NewClient(images.Config{
        BaseURL: os.Getenv("CODEX_LB_URL"),
        Auth:    images.BearerFromEnv("CODEX_LB_API_KEY"),
    })
    if err != nil {
        log.Fatal(err)
    }
    result, err := c.Draw(context.Background(), images.DrawRequest{
        Prompt: "Бумажный кораблик на прозрачном фоне",
        Size: "1024x1024", Transparent: true,
        OnFrame: func(n int, data []byte) {
            fmt.Printf("Черновик %d, %d байт\n", n, len(data))
        },
    })
    if err != nil {
        log.Fatal(err)
    }
    if err := os.WriteFile("boat.img", result.Image().Data, 0600); err != nil {
        log.Fatal(err)
    }
    if result.StreamError != nil {
        log.Print(result.StreamError)
    }
    fmt.Println(result.Image().MediaType, result.Usage.TotalTokens)
}
```

## Явный выбор операции

`Generate` и `Edit` дают доступ к параметрам `Options`. В правке первым идёт оригинал, за ним до 15 референсов в заданном порядке. Прозрачная область PNG-маски отмечает участок оригинала для изменения. Вместо байтов можно передать `ImageURL` или `ImageFileID`.

```go
package drawing

import (
    "context"

    "github.com/Dirard/codex-lb/sdk/go/images"
)

func Create(ctx context.Context, c *images.Client) (*images.Result, error) {
    return c.Generate(ctx, images.GenerateRequest{
        Prompt: "Акварельный маяк в тумане",
        Options: images.Options{Quality: images.QualityHigh, Size: "1024x1536"},
    })
}

func Repaint(ctx context.Context, c *images.Client, base, ref, mask []byte) (*images.Result, error) {
    m := images.ImageBytes(mask)
    return c.Edit(ctx, images.EditRequest{
        Prompt: "Перекрась крышу в цвет с образца",
        Images: []images.InputImage{images.ImageBytes(base), images.ImageBytes(ref)},
        Mask: &m,
        Options: images.Options{PartialImages: 2, Background: images.BackgroundTransparent},
    })
}
```

Сервер выбирает фактические параметры и может вернуть JSON или поток SSE без черновиков. `Options.OnPartialImage` получает исходный индекс кадра от нуля. Обработчики вызываются синхронно. В `Result.Images` лежат готовые файлы с `Data` и `RevisedPrompt`, в `Result.Usage` — расход токенов на весь запрос.

## Ошибки и ограничения

- Для постоянного ключа есть `images.BearerToken(key)`. `BearerFromEnv` перечитывает ключ при каждом вызове. Можно передать `Config.HTTPClient` и `Config.Timeout` (по умолчанию 3 минуты). Более ранний срок из контекста сохраняется.
- `Config.MaxRequestBytes` задаёт лимит JSON запроса в байтах с учётом base64. Ноль оставляет 64 МиБ по умолчанию. Для другого лимита задайте положительное значение, например `128 << 20`, если сервер принимает такие запросы.
- Ответ и каждое событие SSE ограничены 32 МиБ, весь поток — 512 МиБ. Клиент не следует перенаправлениям, не повторяет запрос и не вызывает Responses. Пользовательский HTTP-транспорт тоже должен исключать повторы.
- Для результата SDK проверяет base64, формат и структуру файла, включая контрольные суммы блоков PNG. Он возвращает исходные байты без полной распаковки пикселей. Если приложению нужно декодировать файл, обрабатывайте ошибки декодера выбранного формата.
- Через `errors.As` доступны `*images.RefusalError`, `*images.UsageLimitError`, `*images.APIError` и `*images.TransportError`. В `UsageLimitError.ResetsAt` указано время UTC или нулевое значение, если срок неизвестен. Поля ошибок провайдера могут содержать приватные данные.
- Через `errors.Is` проверяются отмена, превышение срока, `images.ErrInvalidResponse`, `images.ErrResponseTooLarge` и `images.ErrStreamingUnsupported`. Если поток оборвался после готового изображения, вызов вернёт результат и `nil`, а причину сохранит в `Result.StreamError`. Такой запрос уже мог быть оплачен.

Локальные тесты используют только HTTP-заглушки. Из корня репозитория запустите `go -C sdk/go test ./...`.
