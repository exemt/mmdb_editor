# mmdbwriter

Go-пакет для создания и записи файлов в формате MMDB (MaxMind DB v2).

## Установка

```bash
go get github.com/exemt/mmdb_editor/mmdbwriter
```

## Использование

```go
package main

import (
    "os"
    "github.com/exemt/mmdb_editor/mmdbwriter"
)

func main() {
    w := mmdbwriter.New(mmdbwriter.Options{
        DatabaseType: "My-GeoIP",
        Description:  map[string]string{"en": "My custom geo database"},
        IPVersion:    4,
        RecordSize:   mmdbwriter.RecordSize28,
        Languages:    []string{"en"},
    })

    // Вставляем сеть с данными
    w.Insert("8.8.8.0/24", mmdbwriter.NewMap().
        Set("country", mmdbwriter.String("US")).
        Set("city", mmdbwriter.String("Mountain View")).
        Set("latitude", mmdbwriter.Float64(37.386)).
        Set("longitude", mmdbwriter.Float64(-122.0838)),
    )

    w.Insert("192.168.0.0/16", mmdbwriter.NewMap().
        Set("country", mmdbwriter.String("PRIVATE")),
    )

    // Записываем в файл
    f, _ := os.Create("my-geo.mmdb")
    defer f.Close()
    w.WriteTo(f)
}
```

## API

### `New(opts Options) *Writer`

Создаёт writer с настройками:
- `DatabaseType` — тип БД (например `"GeoLite2-City"`)
- `IPVersion` — 4 или 6
- `RecordSize` — 24, 28 или 32 бита на запись
- `Languages` — список языков
- `Description` — описания на разных языках
- `BuildEpoch` — время сборки (по умолчанию now)

### `(*Writer) Insert(cidr string, data DataType) error`

Добавляет CIDR-сеть с ассоциированными данными.

### `(*Writer) WriteTo(w io.Writer) (int64, error)`

Записывает готовый MMDB-файл.

### Типы данных

| Тип Go | MMDB тип |
|--------|----------|
| `String` | UTF-8 string |
| `Uint16`, `Uint32`, `Uint64`, `Uint128` | Unsigned integers |
| `Int32` | Signed 32-bit int |
| `Float32`, `Float64` | Floats |
| `Bool` | Boolean |
| `Bytes` | Raw bytes |
| `Map` | Key-value map |
| `Array` | Ordered array |

## Формат MMDB

Файл состоит из:
1. **Binary Search Tree** — trie по битам IP (глубина 32/128)
2. **Data Section** — сериализованные записи с дедупликацией
3. **Metadata** — информация о БД

Поиск: O(32) для IPv4, O(128) для IPv6 — фиксированное время.
