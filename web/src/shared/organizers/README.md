# Логотипы организаторов

`organizerLogo(game.conditions.organizer, game.city)` возвращает путь к локальному изображению или `undefined`, если совпадения нет. Для Jack Quiz нужен город Санкт-Петербург или СПб, поскольку на аватарке указано SPB.

[Карточка](../GameArt.tsx) показывает выбранную капитаном иллюстрацию из `conditions.icon`. Если поле отсутствует или равно `null`, она подставляет логотип организатора. Для старых игр без совпадения используется лампочка. Логотип в каталоге и на карточке импортированной игры определяется по организатору.

Файлы сохранены 29 декабря 2026 года без изменений. Ссылки нужны для ручного обновления. Во время импорта и показа игры обращаться к этим сайтам за логотипами не нужно.

| Организатор | Локальный файл | Источник |
|---|---|---|
| [60 секунд](https://club60sec.ru/city/sankt-peterburg) | [club60.svg](club60.svg) | [Логотип в шапке](https://club60sec.ru/wp-content/themes/club60/images/logo_header-1.svg) |
| [Шейкер Квиз](https://spb.shakerquiz.ru/) | [shakerquiz.svg](shakerquiz.svg) | [Знак «ШК»](https://spb.shakerquiz.ru/favicon.svg) |
| [Squiz](https://spb.squiz.ru/schedule) | [squiz.svg](squiz.svg) | [Логотип в шапке](https://spb.squiz.ru/home-2026/shared/logo.svg) |
| [Эйнштейн Party](https://spb.albertparty.ru/schedule) | [albertparty.webp](albertparty.webp) | [Персонаж из логотипа в подвале](https://spb.albertparty.ru/static/site-assets/legacy-footer-logo.webp) |
| [Лига Индиго](https://ligaindigo.ru/peterburg) | [ligaindigo.png](ligaindigo.png) | [Логотип в шапке](https://ligaindigo.ru/wp-content/themes/Indigo/images/logo.png) |
| Jack Quiz | [jackquiz.jpg](jackquiz.jpg) | [Аватар сообщества JACK QUIZ СПБ](https://vk.ru/jackquiz_spb) |
| [Квиз, плиз!](https://spb.quizplease.ru/schedule) | [quizplease.png](quizplease.png) | [Иконка сайта](https://spb.quizplease.ru/fav180.png) |

Это сторонние изображения. Отдельных разрешений на их публикацию в составе Quizzy не получали. Перед публичным выпуском следует проверить условия использования у организаторов.
