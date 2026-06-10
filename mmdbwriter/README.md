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

Добавляет CIDR-сеть с ассоциированными данными. Для пересекающихся и вложенных
сетей действует правило «последняя вставка побеждает»:

- вставка сети стирает всё, что раньше хранилось внутри неё;
- вставка подсети внутрь большей сети расщепляет её — подсеть получает новые
  данные, остаток большей сети сохраняет старые.

### `(*Writer) WriteTo(w io.Writer) (int64, error)`

Записывает готовый MMDB-файл.

## RangeSet — редактируемый набор диапазонов

`RangeSet` — отсортированный набор непересекающихся IP-диапазонов с данными:
источник правды для редактирования, который затем сериализуется в `.mmdb`.
Каждый адрес принадлежит ровно одному диапазону (эксклюзивное владение).

### `(*RangeSet) Insert(ranges []Range) ([]Conflict, error)`

Вставляет батч диапазонов по правилу «последняя вставка побеждает»: батч
перекрывает существующие данные, более поздние элементы батча — более ранние.
Соседние диапазоны с одинаковыми данными сливаются автоматически.

Перезапись не молчаливая: возвращается список `Conflict` — участки, где чужие
данные были вытеснены (`Kept` — кто владеет участком теперь, `Lost` — кто
владел раньше). Пустой список = ничего не разрушено.

### `(*RangeSet) InsertFillGaps(ranges []Range) ([]Conflict, error)`

Вставляет батч, закрашивая только свободное пространство: существующие данные
всегда побеждают. Удобно для подмешивания менее доверенного фида под ручные
правки. В `Conflict` возвращаются отклонённые участки (`Kept` — существующие
данные, которые остались, `Lost` — запрошенные, которые не применились).

### `(*RangeSet) Delete(ranges []Range) (int, error)`

Удаляет диапазоны по строгому совпадению границ (start и end). Важно: слияние
при вставке уничтожает исходные границы — после вставки `[10-20]` и `[21-30]`
с одинаковыми данными в сете лежит один `[10-30]`, и `Delete([10-20])` ничего
не найдёт. Для удаления адресного пространства независимо от текущих границ
используйте `Carve`.

### `(*RangeSet) Carve(ranges []Range) error`

Вырезает участки адресного пространства из всех задетых диапазонов
(set-difference): не требует точного совпадения границ.

### Равенство данных

Данные сравниваются по канонической сериализованной форме: `Map` кодируется с
сортировкой ключей, поэтому порядок вызовов `Set` не влияет на равенство,
слияние диапазонов и дедупликацию data-секции.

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
