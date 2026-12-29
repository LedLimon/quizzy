import { useEffect, useState } from 'react';
import type { Client, Schema } from '../api/client';
import { GameArt } from '../shared/GameArt';
import { ComboBox } from './ComboBox';
import { DateTimeField } from './DateTimeField';
import { DraftBookingFields } from './DraftBookingFields';
import { domain, emptyDraftBooking, priceText, readDraftBooking } from './form';
import type { DraftBookingForm } from './form';
import { MissingConditions } from './SchedulePreview';
import { cityOptions, hasName, matchesOrganizer, organizerKey, providerNames, relatedOptions, uniqueNames } from './options';
import type { SeriesInfo } from './options';
import { editionTitle, normalized } from './series';
import { displayValue, inputValue, isDay, toInstant, when } from './time';

type Event = Schema['CatalogEvent'];
export type CatalogSelection = { event: Event; joinCreator: boolean; fields: Schema['GameFields'] };
type Choice = DraftBookingForm & { joinCreator: boolean };
type Format = 'OFFLINE' | 'ONLINE';
type Filters = { city: string; first: string; last: string; league?: string; format?: Format };

type Props = {
  api: Client;
  team: Schema['Membership'];
  settings: Schema['Settings'];
  games: Schema['Game'][];
  series: SeriesInfo[];
  remember: (catalog: Schema['Catalog']) => void;
  weeks: string[][];
  accessError: (error: unknown) => boolean;
  add: (selections: CatalogSelection[]) => void;
  manual: () => void;
  openPublished: (game: Schema['Game']) => void;
};

export function Catalog({ api, team, settings, games, series, remember, weeks, accessError, add, manual, openPublished }: Props) {
  const { teamId, timeZone } = team;
  const nextWeek = weeks[1] ?? weeks[0];
  const min = weeks[0][0];
  const max = weeks.at(-1)!.at(-1)!;
  const [filters, setFilters] = useState<Filters>({
    city: settings.city, first: nextWeek[0], last: nextWeek.at(-1)!,
  });
  const [organizer, setOrganizer] = useState('');
  const [seriesName, setSeriesName] = useState('');
  const [league, setLeague] = useState('');
  const [favorites, setFavorites] = useState(false);
  const [catalog, setCatalog] = useState<Schema['Catalog']>();
  const [selected, setSelected] = useState(new Map<string, Choice>());
  const [error, setError] = useState('');
  const [attempt, setAttempt] = useState(0);

  useEffect(() => {
    const controller = new AbortController();
    const { signal } = controller;
    const { first, last, city, league, format } = filters;
    const afterLast = new Date(Date.parse(last) + 86400000).toISOString().slice(0, 10);
    const from = toInstant(first + 'T00:00', timeZone);
    const to = toInstant(afterLast + 'T00:00', timeZone);
    if (!from || !to) {
      setError('Граница периода недоступна в часовом поясе команды. Выберите другие даты.');
      return;
    }
    api.get('/teams/{teamId}/catalog', {
      path: { teamId }, query: { city: city || undefined, from, to, league, format },
    }, signal).then(result => {
      if (signal.aborted) return;
      setCatalog(result);
      remember(result);
    }, problem => {
      if (!signal.aborted && !accessError(problem)) {
        setError('Каталог недоступен. Повторите поиск или создайте игру вручную.');
      }
    });
    return () => controller.abort();
  }, [api, teamId, timeZone, filters, attempt, accessError, remember]);

  const items = new Map(catalog?.items.map(event => [event.catalogEventId, event]));
  const linkedGame = (event: Event) => games.find(game => game.gameId === event.selectedGameId);
  const selectable = (event: Event) => {
    const game = linkedGame(event);
    return event.status === 'ACTIVE' && Date.parse(event.conditions.startsAt) > Date.now() &&
      (!event.selectedGameId || (game?.status === 'DRAFT' && game.actions.canManage));
  };
  const chosen = [...selected].flatMap(([id, choice]) => {
    const event = items.get(id);
    if (!event || !selectable(event)) return [];
    const booking = readDraftBooking(choice);
    return [{ event, joinCreator: choice.joinCreator, fields: choice.bookingConfirmed ? booking.fields : {},
      invalid: Object.keys(booking.errors).length > 0 }];
  });
  const organizers = uniqueNames(series.map(item => item.organizer), organizerKey);
  const exactOrganizer = organizers.some(name => organizerKey(name) === organizerKey(organizer));
  const options = relatedOptions(organizer, series, settings.favoriteLeagues);
  const seriesQuery = normalized(seriesName);
  const exactSeries = hasName(options.series, seriesQuery);
  const matches = [...items.values()].filter(event => (!favorites || event.favorite) &&
    matchesOrganizer(event.conditions.organizer, organizer, exactOrganizer) &&
    (exactSeries ? normalized(event.conditions.series ?? '') === seriesQuery
      : normalized(event.conditions.series ?? '').includes(seriesQuery)))
    .sort((a, b) => Number(b.favorite) - Number(a.favorite) ||
      Date.parse(a.conditions.startsAt) - Date.parse(b.conditions.startsAt));

  function changeOrganizer(next: string) {
    setOrganizer(next);
    if (!next.trim() || organizerKey(next) === organizerKey(organizer)) return;
    const related = relatedOptions(next, series);
    if (!hasName(related.series, seriesName)) setSeriesName('');
    if (!hasName(related.league, league)) setLeague('');
    // The server already filtered out games from other leagues. Restore them when switching organizers.
    if (filters.league && !hasName(related.league, filters.league)) {
      setCatalog(undefined);
      setError('');
      setFilters({ ...filters, league: undefined });
    }
  }

  return <>
    <h1>Найти игры</h1>
    <form className="cap-panel" onSubmit={event => {
      event.preventDefault();
      const data = new FormData(event.currentTarget);
      const first = inputValue(String(data.get('first')));
      const last = inputValue(String(data.get('last')));
      if (![first, last].every(day => isDay(day) && day >= min && day <= max)) {
        setError('Выберите даты с ' + displayValue(min) + ' по ' + displayValue(max) + '.');
        return;
      }
      if (first > last) {
        setError('Последняя дата должна быть не раньше первой.');
        return;
      }
      setError('');
      setCatalog(undefined);
      setSelected(new Map());
      setFilters({
        first, last, city: String(data.get('city')).trim(), league: String(data.get('league')).trim() || undefined,
        format: (data.get('format') || undefined) as Format | undefined,
      });
    }}>
      <ComboBox name="city" label="Город" defaultValue={filters.city}
        options={cityOptions([settings.city, filters.city, ...games.map(game => game.city)])} />
      <div className="cap-pair">
        <DateTimeField kind="date" label="Дата с" name="first" required defaultValue={filters.first} min={min} max={max} />
        <DateTimeField kind="date" label="Дата по" name="last" required defaultValue={filters.last} min={min} max={max} />
      </div>
      <small>Ближайшие 14 дней · {timeZone}</small>
      <ComboBox name="organizer" label="Организатор" value={organizer} onChange={changeOrganizer} emptyLabel="Любой"
        options={organizers} />
      <ComboBox name="series" label="Серия" value={seriesName} onChange={setSeriesName} emptyLabel="Любая"
        options={options.series} />
      <ComboBox name="league" label="Лига" value={league} onChange={setLeague} emptyLabel="Любая"
        options={options.league} />
      <label>Формат<select name="format" aria-label="Формат" defaultValue={filters.format ?? ''}>
        <option value="">Любой</option><option value="OFFLINE">Очно</option><option value="ONLINE">Онлайн</option>
      </select></label>
      <button className="action" type="submit">Найти</button>
    </form>
    {(filters.city || settings.city).trim().toLocaleLowerCase('ru') === 'санкт-петербург' &&
      <a href="https://spb.findquiz.ru/quiz/search" target="_blank" rel="noreferrer">Афиша Петербурга на FindQuiz ↗</a>}
    <button className="action" onClick={manual}>Создать вручную</button>
    {error && <p role="alert">{error}</p>}
    {error && !catalog && <button className="action" onClick={() => {
      setError('');
      setAttempt(n => n + 1);
    }}>Повторить поиск</button>}
    {!catalog && !error && <p role="status">Загружаем каталог…</p>}
    {catalog && <>
      {catalog.sources.length > 0 && <section className="cap-panel cap-game" aria-label="Состояние источников">
        <h2>Источники</h2>
        {catalog.sources.map(source => <div key={source.provider} className="cap-source">
          <strong>{providerNames[source.provider] ?? source.provider}</strong>
          <small>{source.lastSuccessAt
            ? <>Последнее обновление · <time dateTime={source.lastSuccessAt}>{when(source.lastSuccessAt, timeZone)}</time></>
            : 'Успешных обновлений пока нет'}</small>
          {source.status === 'FAILED' && <p className="cap-warning">Сайт не обновился. Проверьте данные у организатора.</p>}
          {source.status === 'PARTIAL' && <p className="warning">Источник обновился частично.</p>}
          {source.warnings.map((message, index) => <p key={index}>{message}</p>)}
        </div>)}
      </section>}
      <section className="cap-panel cap-game" aria-label="Фильтры результатов">
        <label className="cap-check">
          <input type="checkbox" checked={favorites} onChange={event => setFavorites(event.target.checked)} />
          Только избранное
        </label>
        {favorites && <small>Здесь собраны серии, которые команда уже публиковала, и игры, отмеченные в настройках команды.</small>}
      </section>
      {matches.length === 0 && <p>По этим фильтрам игр нет.</p>}
      {matches.map(event => {
        const { conditions: c, catalogEventId: id } = event;
        const game = linkedGame(event);
        const choice = selected.get(id);
        const booking = choice && readDraftBooking(choice);
        const sources = [...new Set(event.sourceUrls)].flatMap(url => {
          const host = domain(url);
          return host ? [{ url, host }] : [];
        });
        return <article className="cap-panel cap-game" key={id}>
          <small>{when(c.startsAt, event.timeZone)} · {event.timeZone}{event.favorite && ' · Избранное'}</small>
          <div className="game-heading">
            <GameArt conditions={c} city={filters.city} />
            <div>
              <h3>{editionTitle(c.title, c.number)}</h3>
              <p>{[c.organizer, c.series, c.league].filter(Boolean).join(' · ')}</p>
            </div>
          </div>
          <p>{c.format === 'ONLINE' ? ['Онлайн', c.instructions].filter(Boolean).join(' · ') :
            [c.format === 'OFFLINE' && 'Очно', c.venue, c.address].filter(Boolean).join(' · ')}</p>
          <p>{priceText(c.price)}{c.organizerLimit && ' · До ' + c.organizerLimit + ' игроков'}</p>
          {sources.length > 0 && <div className="cap-buttons">{sources.map(({ url, host }) =>
            <a key={url} href={url} target="_blank" rel="noreferrer">{host}</a>)}</div>}
          {event.status === 'CHECK_REQUIRED' && <p className="cap-warning">Карточка пропала из афиши или требует проверки. Свяжитесь с организатором.</p>}
          {event.status === 'CANCELLED' && <p className="cap-warning">В афише указана отмена. Проверьте её у организатора.</p>}
          {event.warnings.map((message, index) => <p key={index} className="warning">{message}</p>)}
          {game?.status !== 'PUBLISHED' && <MissingConditions conditions={game?.conditions ?? c} />}
          {game?.status === 'PUBLISHED' ? <button className="action" onClick={() => openPublished(game)}>Уже в расписании</button>
            : selectable(event) ? <>
              <label className="cap-check">
                <input type="checkbox" aria-label={'Выбрать «' + editionTitle(c.title, c.number) + '»'}
                  checked={selected.has(id)} onChange={e => {
                    const next = new Map(selected);
                    if (e.target.checked) next.set(id, { ...emptyDraftBooking, joinCreator: false });
                    else next.delete(id);
                    setSelected(next);
                  }} />
                {game ? 'Выбрать существующий черновик' : 'Выбрать игру'}
              </label>
              {!game && choice && booking && <>
                <label className="cap-check">
                  <input type="checkbox" checked={choice.joinCreator}
                    onChange={e => setSelected(new Map(selected).set(id, { ...choice, joinCreator: e.target.checked }))} />
                  Я тоже играю
                </label>
                <DraftBookingFields value={choice} errors={booking.errors} showAcceptance={booking.showAcceptance}
                  change={value => setSelected(new Map(selected).set(id, { ...choice, ...value }))} />
              </>}
            </> : event.selectedGameId && <strong>Уже добавлена в команду</strong>}
        </article>;
      })}
      {chosen.length > 0 && <button className="cap-primary cap-preview" disabled={chosen.some(item => item.invalid)}
        onClick={() => add(chosen)}>
        Добавить в черновики · {chosen.length}
      </button>}
    </>}
  </>;
}
