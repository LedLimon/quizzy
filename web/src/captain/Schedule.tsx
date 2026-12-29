import { useEffect, useEffectEvent, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { ApiError } from '../api/client';
import type { Client, Schema } from '../api/client';
import { Icon } from '../shared/Icon';
import type { TelegramApp } from '../telegram/initialize';
import { watchActivity } from '../telegram/session';
import { Catalog, type CatalogSelection } from './Catalog';
import { GameEditor } from './GameEditor';
import { GameManagement } from './GameManagement';
import type { Change, ManagedDetail } from './GameManagement';
import { Publications } from './Publications';
import { Tasks } from './Tasks';
import type { EditorData, Errors, Form } from './form';
import { useCatalogSeries } from './useCatalogSeries';
import { GameSummary, missingConditions, SchedulePreview, type SelectedPreview } from './SchedulePreview';
import { localTime, schedulePeriod, shortDate, when } from './time';
import './captain.css';

type Props = {
  api: Client;
  team: Schema['Membership'];
  telegram: TelegramApp;
  accessError: (error: unknown) => boolean;
};
type Game = Schema['Game'];
type GameScreen = {
  kind: 'game'; detail: ManagedDetail; members: Schema['Member'][]; rosterOpen?: boolean;
  offers?: Schema['SeatOffer'][]; offersUnavailable?: boolean;
};
type Screen =
  | { kind: 'schedule' }
  | { kind: 'catalog' }
  | GameScreen
  | { kind: 'edit'; data: EditorData }
  | { kind: 'cancel'; game: Game }
  | { kind: 'preview'; preview: SelectedPreview; drafts: Schema['DraftVersion'][] };

export function CaptainSchedule(props: Props) {
  const [open, setOpen] = useState(false);
  return <>
    <button className="action cap-entry" onClick={() => setOpen(true)}>
      <Icon name="star" /> Управление
    </button>
    {open && createPortal(<Workspace {...props} close={() => setOpen(false)} />, document.body)}
  </>;
}

type DialogProps = Props & { close: () => void };

export function ManagedGame(props: DialogProps & { gameId: string }) {
  return createPortal(<Workspace {...props} />, document.body);
}

function Workspace({ api, team, telegram, accessError, close, gameId }: DialogProps & { gameId?: string }) {
  const dialog = useRef<HTMLDialogElement>(null);
  const controller = useRef<AbortController | null>(null);
  const rosterRequest = useRef<AbortController | null>(null);
  const [screen, setScreen] = useState<Screen>({ kind: 'schedule' });
  const [settings, setSettings] = useState<Schema['Settings']>();
  const [games, setGames] = useState<Game[]>([]);
  const [publications, setPublications] = useState<Schema['PublicationRecord'][]>();
  const [publicationId, setPublicationId] = useState<string>();
  const [week, setWeek] = useState(0);
  const [selected, setSelected] = useState<string[]>([]);
  const [reason, setReason] = useState('');
  const [running, setRunning] = useState(false);
  const [resolving, setResolving] = useState(false);
  const busy = running || resolving;
  const [failure, setFailure] = useState('');
  const [fieldErrors, setFieldErrors] = useState<Errors>({});
  const [notice, setNotice] = useState('');
  const [retry, setRetry] = useState<() => void>();
  const [catalogRevision, setCatalogRevision] = useState(0);
  const { teamId, teamName, timeZone } = team;
  const catalog = useCatalogSeries(api, teamId, screen.kind === 'edit' && team.canManageTeam, accessError);
  const series = [...games.map(game => game.conditions), ...catalog.rows];
  const path = { teamId };
  const { weeks, from, to } = schedulePeriod(localTime(Date.now(), timeZone).slice(0, 10), timeZone);
  const dayOf = (g: Game) => localTime(g.conditions.startsAt, g.timeZone).slice(0, 10);
  // The API window is in the current team zone. At either edge a game
  // published in a different zone may have a local date outside that window.
  const weekOf = (g: Game) => {
    const start = Date.parse(g.conditions.startsAt);
    if (start < Date.parse(from) || start >= Date.parse(to)) return -1;
    const day = dayOf(g);
    if (day < weeks[0][0]) return 0;
    if (day > weeks.at(-1)!.at(-1)!) return weeks.length - 1;
    return weeks.findIndex(w => w.includes(day));
  };
  const currentWeek = weeks[week] ? week : 0;
  const byDay = new Map<string, Game[]>(weeks[currentWeek].map(day => [day, []]));
  for (const game of games) {
    if (weekOf(game) !== currentWeek) continue;
    const day = dayOf(game);
    if (!byDay.has(day)) byDay.set(day, []);
    byDay.get(day)!.push(game);
  }
  const selectedDrafts = games.filter(g => g.status === 'DRAFT' && selected.includes(g.gameId));
  const drafts = selectedDrafts.map(g => ({ gameId: g.gameId, expectedVersion: g.version }));
  const hasIncompleteDraft = selectedDrafts.some(g => missingConditions(g.conditions).length);

  function clearError() {
    setFailure('');
    setFieldErrors({});
    setRetry(undefined);
  }
  function show(next: Screen, message = '') {
    rosterRequest.current?.abort();
    clearError();
    setNotice(message);
    setScreen(next);
    dialog.current?.scrollTo(0, 0);
  }
  function back() {
    if (gameId || screen.kind === 'schedule') close();
    else show({ kind: 'schedule' });
  }

  async function readGames(signal: AbortSignal) {
    const list = await api.get('/teams/{teamId}/manage/games', { path, query: { from, to } }, signal);
    signal.throwIfAborted();
    return list.items.filter(g => g.teamId === teamId && (g.status === 'DRAFT' || g.status === 'PUBLISHED'));
  }

  async function readManagedGame(id: string, signal: AbortSignal, allowCancellation = false) {
    const detail = await api.get('/teams/{teamId}/games/{gameId}', { path: { teamId, gameId: id } }, signal);
    signal.throwIfAborted();
    return checkedDetail(id, detail, allowCancellation);
  }

  function checkedDetail(id: string, detail: Schema['GameDetail'], allowCancellation = false) {
    const { game, management, lineup } = detail;
    if (game.teamId !== teamId || game.gameId !== id || game.status !== 'PUBLISHED' ||
        (Date.parse(game.conditions.startsAt) <= Date.now() && !(allowCancellation && game.actions.canCancel)) ||
        !game.actions.canManage || !management || !lineup ||
        (!team.canManageTeam && game.captain?.memberId !== team.memberId)) throw new ApiError(403);
    return { ...detail, management, lineup };
  }

  function updateGame(game: Game) {
    setGames(old => old.map(g => g.gameId === game.gameId ? game : g));
  }

  async function readOffers(id: string, signal: AbortSignal) {
    const { items } = await api.get('/teams/{teamId}/games/{gameId}/seat-offers', { path: { teamId, gameId: id } }, signal);
    return items;
  }

  async function readGameScreen(view: GameScreen, signal: AbortSignal): Promise<GameScreen> {
    const id = view.detail.game.gameId;
    const offers = view.rosterOpen ? await readOffers(id, signal) : undefined;
    const detail = await readManagedGame(id, signal);
    return { ...view, detail, offers, offersUnavailable: false };
  }

  async function manage(id: string, signal: AbortSignal, rosterOpen = false) {
    const detail = await readManagedGame(id, signal, true);
    if (Date.parse(detail.game.conditions.startsAt) <= Date.now()) {
      if (!detail.game.actions.canCancel) throw new ApiError(403);
      setReason('');
      show({ kind: 'cancel', game: detail.game });
      return;
    }
    const members = await api.get('/teams/{teamId}/members', { path, query: { gameId: id } }, signal);
    const view: GameScreen = { kind: 'game', detail, members: members.items, rosterOpen };
    const next = rosterOpen ? await readGameScreen(view, signal) : view;
    signal.throwIfAborted();
    updateGame(next.detail.game);
    show(next);
  }

  function editManagedGame() {
    if (screen.kind !== 'game') return;
    const { detail, members } = screen;
    const { game, management } = detail;
    show({ kind: 'edit', data: {
      team: { ...team, timeZone: game.timeZone }, detail, members, templates: [],
      defaults: {
        minToBook: game.minToBook, capacity: management.capacity, waitlistEnabled: game.waitlistEnabled,
        reminders: management.reminders, deadlineMinutesBeforeStart: null,
      },
    } });
  }

  async function load(signal: AbortSignal) {
    if (gameId) return manage(gameId, signal);
    const [config, items] = await Promise.all([
      api.get('/teams/{teamId}/settings', { path }, signal), readGames(signal), readPublications(signal),
    ]);
    signal.throwIfAborted();
    setSettings(config);
    setGames(items);
  }

  function submit(send: (signal: AbortSignal) => Promise<Change>, kind?: 'reminder' | 'seat-offer') {
    if (screen.kind !== 'game') return;
    const { game } = screen.detail;
    void run(async signal => {
      const current = await readManagedGame(game.gameId, signal);
      if (kind === 'reminder' && !current.game.actions.canRemind) throw new ApiError(403);
      // The server checks the exact offer under the game lock, even if another place changed.
      if (kind !== 'seat-offer' && (current.game.version !== game.version || current.game.rosterVersion !== game.rosterVersion)) {
        updateGame(current.game);
        show({ ...screen, detail: current, offersUnavailable: screen.rosterOpen });
        setFailure('Условия или состав изменились. Проверьте обновлённую игру перед подтверждением.');
        return;
      }
      const result = await send(signal).catch(error => {
        if (kind === 'seat-offer' && error instanceof ApiError && error.detail?.code === 'STALE_OFFER') return null;
        throw error;
      });
      signal.throwIfAborted();
      if (result && 'game' in result) {
        const detail = checkedDetail(game.gameId, result);
        updateGame(detail.game);
        show({ ...screen, detail }, 'Бронь обновлена');
        return;
      }
      if (result && 'acceptedAt' in result) {
        show({ ...screen, detail: current }, 'Напоминание в очереди');
        return;
      }
      if (result && (result.teamId !== teamId || result.gameId !== game.gameId)) throw new ApiError(403);
      const message = result?.message ?? 'Приглашение уже закрыто';
      // Once a write succeeds only retry the read, never the command.
      const refresh = async (signal: AbortSignal) => {
        const next = await readGameScreen(screen, signal);
        signal.throwIfAborted();
        updateGame(next.detail.game);
        show(next, message);
      };
      try {
        await refresh(signal);
      } catch (error) {
        if (signal.aborted || accessError(error)) return;
        setFailure(message + '. Не удалось обновить игру.');
        setRetry(() => () => run(refresh));
      }
    });
  }

  async function readPublications(signal: AbortSignal, publishedIds?: string[]) {
    try {
      const { items } = await api.get('/teams/{teamId}/publications', { path }, signal);
      signal.throwIfAborted();
      if (items.some(p => p.teamId !== teamId)) throw new ApiError(403);
      setPublications(items);
      setPublicationId(previous => {
        const match = items.find(p => publishedIds
          ? p.gameIds.length === publishedIds.length && publishedIds.every(id => p.gameIds.includes(id))
          : p.publicationId === previous);
        return (match ?? items[0])?.publicationId;
      });
    } catch (error) {
      if (signal.aborted || accessError(error)) return;
      // A delivery outage must not prevent editing drafts or allow stale decisions.
      setPublications(undefined);
    }
  }

  async function afterChange(signal: AbortSignal, refresh: 'games' | 'schedule') {
    // Saving succeeded. A failed read must never trigger another write.
    try {
      if (refresh === 'schedule') await load(signal);
      else setGames(await readGames(signal));
    } catch (error) {
      if (!signal.aborted && !accessError(error)) {
        setFailure('Изменения сохранены. Обновите расписание для проверки.');
      }
    }
  }

  // Keep the prepared command (including its idempotency key) for ambiguous network failures.
  async function run(task: (signal: AbortSignal) => Promise<void>, repeat = false) {
    if (controller.current) return;
    rosterRequest.current?.abort();
    const request = new AbortController();
    controller.current = request;
    const { signal } = request;
    setRunning(true);
    clearError();
    setNotice('');
    try {
      if (repeat) {
        const me = await api.get('/me', {}, signal);
        if (!me.teams.some(t => t.teamId === teamId && t.memberId === team.memberId && (gameId || t.canManageTeam))) {
          throw new ApiError(403);
        }
        if (gameId) {
          await readManagedGame(gameId, signal, screen.kind === 'cancel');
        } else if (screen.kind === 'preview') {
          const current = await readGames(signal);
          if (screen.drafts.every(d =>
            current.some(g => g.gameId === d.gameId && g.status === 'PUBLISHED'))) {
            setGames(current);
            setSelected([]);
            show({ kind: 'schedule' }, 'Игры уже опубликованы. Запись открыта.');
            await readPublications(signal, screen.drafts.map(d => d.gameId));
            return;
          }
        }
      }
      await task(signal);
    } catch (error) {
      if (signal.aborted || accessError(error)) return;
      if (error instanceof ApiError && error.detail?.code === 'PIN_TOO_LARGE') {
        if (screen.kind === 'edit' && screen.data.detail) {
          const message = 'Сообщение не помещается. Сократите текст игры и проверьте изменения ещё раз.';
          setFieldErrors({ form: message });
          setFailure(message);
        } else {
          show({ kind: 'schedule' });
          setFailure('Даже компактное сообщение не помещается. Выберите меньше игр. Выбор сохранён.');
        }
      } else if (error instanceof ApiError && error.detail?.code === 'CAPACITY_BELOW_ROSTER') {
        setFieldErrors({ capacity: 'Увеличьте лимит или измените состав.' });
        setFailure('Лимит меньше текущего состава. Проверьте число участников.');
      } else if (error instanceof ApiError && error.detail?.code === 'WAITLIST_NOT_EMPTY') {
        setFieldErrors({ waitlistEnabled: 'Оставьте резерв включённым, пока в нём есть игроки.' });
        setFailure('В резерве есть игроки. Сначала освободите резерв.');
      } else if (error instanceof ApiError && error.status === 409) {
        const stalePreview = screen.kind === 'preview' ? 'Предпросмотр устарел. ' : '';
        setGames([]);
        setSettings(undefined);
        show({ kind: 'schedule' });
        try {
          await load(signal);
          setFailure(gameId ? 'Условия изменились. Проверьте актуальные данные игры.' :
            stalePreview + 'Условия изменились. Загружены актуальные игры. Проверьте их и откройте предпросмотр заново.');
        } catch (reloadError) {
          if (!signal.aborted && !accessError(reloadError)) setFailure(stalePreview + 'Условия изменились. Обновите расписание.');
        }
      } else if (error instanceof ApiError && error.status === 422) {
        const fields = error.detail?.fieldErrors ?? [];
        setFieldErrors(Object.fromEntries(fields.map(e => {
          const key = e.field.split('.').at(-1);
          if (key === 'amountKopecks') return [e.field.includes('extra.') ? 'extraAmount' : 'amount', e.message];
          if (key === 'unit' && e.field.includes('extra.')) return ['extraUnit', e.message];
          return [key, e.message];
        })));
        setFailure([error.detail?.message ?? 'Проверьте условия', ...fields.map(e => e.message)].join(' '));
        if (screen.kind === 'preview') setScreen({ kind: 'schedule' });
      } else {
        setFailure(error instanceof ApiError && error.detail?.code === 'INTERNAL_ERROR'
          ? 'Ошибка сервера. Повторите запрос. Номер запроса ' + error.detail.requestId
          : 'Не удалось подтвердить результат. Повторите запрос.');
        setRetry(() => () => run(task, true));
      }
    } finally {
      if (controller.current === request) {
        controller.current = null;
        setRunning(false);
      }
    }
  }

  useEffect(() => {
    const modal = dialog.current!;
    modal.showModal();
    void run(load);
    return () => {
      controller.current?.abort();
      controller.current = null;
      modal.close();
    };
  }, []);

  const rosterGameId = screen.kind === 'game' && screen.rosterOpen ? screen.detail.game.gameId : undefined;
  const refreshOpenRoster = useEffectEvent(async (signal: AbortSignal) => {
    if (screen.kind !== 'game' || controller.current || retry) return;
    if (Date.parse(screen.detail.game.conditions.startsAt) <= Date.now()) {
      if (gameId) close();
      else show({ kind: 'schedule' }, 'Игра уже началась');
      return;
    }
    try {
      const next = await readGameScreen(screen, signal);
      signal.throwIfAborted();
      updateGame(next.detail.game);
      setScreen(next);
    } catch (error) {
      if (!signal.aborted && !accessError(error)) setScreen({ ...screen, offersUnavailable: true });
    }
  });

  useEffect(() => {
    if (!rosterGameId) return;
    let timer: number | undefined;
    function refresh() {
      if (rosterRequest.current) return;
      const request = new AbortController();
      rosterRequest.current = request;
      void refreshOpenRoster(request.signal).finally(() => {
        if (rosterRequest.current === request) rosterRequest.current = null;
      });
    }
    function stop() {
      window.clearInterval(timer);
      rosterRequest.current?.abort();
      rosterRequest.current = null;
    }
    const unwatch = watchActivity(telegram, active => {
      stop();
      if (active) {
        refresh();
        timer = window.setInterval(refresh, 15000);
      }
    });
    return () => { stop(); unwatch(); };
  }, [rosterGameId, telegram]);

  function addCatalogDrafts(selections: CatalogSelection[]) {
    const commands = selections.map(({ event, joinCreator, fields }) => {
      const { catalogEventId, version: catalogVersion, selectedGameId } = event;
      if (selectedGameId) {
        return async () => {
          const game = games.find(g => g.gameId === selectedGameId);
          if (game?.status !== 'DRAFT' || !game.actions.canManage) throw new ApiError(409);
          return { game };
        };
      }
      return api.command('post', '/teams/{teamId}/games', {
        path, body: { catalogEventId, catalogVersion, fields, joinCreator },
      });
    });
    // Keep progress and the prepared commands when retrying after an uncertain response.
    let index = 0;
    let added = 0;
    let weekToShow = -1;
    void run(async signal => {
      for (; index < commands.length; index++) {
        try {
          const { game } = await commands[index](signal);
          signal.throwIfAborted();
          if (game.teamId !== teamId || game.status !== 'DRAFT' || !game.actions.canManage) throw new ApiError(403);
          const gameWeek = weekOf(game);
          if (gameWeek >= 0) {
            setGames(old => old.some(g => g.gameId === game.gameId)
              ? old.map(g => g.gameId === game.gameId ? game : g) : [...old, game]);
            setSelected(ids => ids.includes(game.gameId) ? ids : [...ids, game.gameId]);
            if (weekToShow < 0) weekToShow = gameWeek;
          }
          if (!selections[index].event.selectedGameId) added++;
        } catch (error) {
          if (!(error instanceof ApiError) || ![404, 409, 422].includes(error.status)) throw error;
          setCatalogRevision(n => n + 1);
          await afterChange(signal, 'games');
          signal.throwIfAborted();
          const problem = error.status === 404 ? 'Карточка больше недоступна.' : error.status === 409
            ? 'Данные каталога изменились или игра уже добавлена.' :
              error.detail?.fieldErrors?.map(field => field.message).join(' ') || 'Проверьте условия игры или создайте её вручную.';
          setFailure('«' + selections[index].event.conditions.title + '». ' + problem +
            ' Проверьте обновлённый каталог. Черновики добавлены · ' + added);
          return;
        }
      }
      if (weekToShow >= 0) setWeek(weekToShow);
      show({ kind: 'schedule' }, added ? 'Черновики добавлены · ' + added : 'Черновики выбраны');
    });
  }

  function edit(game?: Game) {
    void run(async signal => {
      const [members, templates, detail] = await Promise.all([
        api.get('/teams/{teamId}/members', { path }, signal),
        api.get('/teams/{teamId}/templates', { path, query: { includeHistory: true } }, signal),
        game && api.get('/teams/{teamId}/games/{gameId}', { path: { teamId, gameId: game.gameId } }, signal),
      ]);
      if (detail && (detail.game.teamId !== teamId || detail.game.gameId !== game?.gameId ||
        !detail.game.actions.canManage || !detail.management || !['DRAFT', 'PUBLISHED'].includes(detail.game.status))) {
        throw new ApiError(403);
      }
      show({ kind: 'edit', data: {
        team: detail ? { ...team, timeZone: detail.game.timeZone } : team,
        detail, defaults: settings!.defaults, members: members.items, templates: templates.items,
        city: settings!.city, history: templates.history, venues: templates.venues,
      } });
    });
  }

  function save(fields: Schema['GameFields'], form: Form) {
    if (screen.kind !== 'edit') return;
    const current = screen.data.detail?.game;
    const send = current
      ? api.command('patch', '/teams/{teamId}/games/{gameId}', {
        path: { teamId, gameId: current.gameId }, body: {
          expectedVersion: current.version, fields,
          confirmedStartsAt: current.status === 'PUBLISHED' ? current.conditions.startsAt : undefined,
        },
      })
      : api.command('post', '/teams/{teamId}/games', {
        path, body: { fields, joinCreator: form.joinCreator, templateKey: form.templateKey || undefined },
      });
    void run(async signal => {
      if (gameId) await readManagedGame(gameId, signal);
      const { game } = await send(signal);
      if (game.teamId !== teamId || (current && game.gameId !== current.gameId)) {
        accessError(new ApiError(403));
        return;
      }
      if (gameId) {
        close();
        return;
      }
      const index = weekOf(game);
      setGames(old => [...old.filter(g => g.gameId !== game.gameId), ...(index >= 0 ? [game] : [])]);
      if (index >= 0) setWeek(index);
      if (game.status === 'DRAFT' && index >= 0) setSelected(ids => [...new Set([...ids, game.gameId])]);
      show({ kind: 'schedule' }, index < 0 ? 'Сохранено за пределами ближайших 14 дней.' :
        game.status === 'DRAFT' ? 'Черновик сохранён' : 'Изменения сохранены');
      if (game.status === 'PUBLISHED') await readPublications(signal);
    });
  }

  function preview() {
    const send = api.command('post', '/teams/{teamId}/schedule/preview', { path, body: { drafts } });
    void run(async signal => {
      const result = await send(signal);
      if (result.teamId !== teamId || result.games.some(g => g.teamId !== teamId)) {
        accessError(new ApiError(403));
        return;
      }
      if (result.scope !== 'SELECTED_DRAFTS' || !result.pinSize) {
        setFailure('Предпросмотр устарел. Откройте его заново для выбранных игр.');
        return;
      }
      if (result.games.length !== drafts.length || drafts.some(d => !result.games.some(g =>
        g.gameId === d.gameId && g.status === 'DRAFT' && g.version === d.expectedVersion))) {
        throw new ApiError(409);
      }
      if (result.pinSize.used > result.pinSize.limit) {
        setFailure('Сообщение не помещается. Выберите меньше игр. Выбор сохранён.');
        return;
      }
      show({ kind: 'preview', preview: { ...result, pinSize: result.pinSize }, drafts });
    });
  }

  function publish() {
    if (screen.kind !== 'preview') return;
    const send = api.command('post', '/teams/{teamId}/schedule/publish', {
      path, body: { drafts: screen.drafts, expectedPreviewVersion: screen.preview.previewVersion },
    });
    void run(async signal => {
      const result = await send(signal);
      if (result.teamId !== teamId || result.gameIds.length !== screen.drafts.length ||
          screen.drafts.some(d => !result.gameIds.includes(d.gameId))) {
        accessError(new ApiError(403));
        return;
      }
      if (result.publicationId && result.delivery) {
        const record = { ...result, publicationId: result.publicationId, delivery: result.delivery };
        setPublications(old => [record, ...(old ?? []).filter(p => p.publicationId !== record.publicationId)]);
        setPublicationId(record.publicationId);
      } else {
        await readPublications(signal, result.gameIds);
      }
      setGames(old => old.filter(g => !result.gameIds.includes(g.gameId)));
      setSelected([]);
      show({ kind: 'schedule' }, 'Игры сохранены. Запись открыта.');
      await afterChange(signal, 'games');
    });
  }

  function cancel(game: Game) {
    const send = api.command('post', '/teams/{teamId}/games/{gameId}/cancel', {
      path: { teamId, gameId: game.gameId }, body: { expectedVersion: game.version, reason: reason.trim() ? reason : null },
    });
    void run(async signal => {
      if (gameId && !(await readManagedGame(gameId, signal, true)).game.actions.canCancel) throw new ApiError(403);
      await send(signal);
      if (gameId) return close();
      setGames(old => old.filter(g => g.gameId !== game.gameId));
      show({ kind: 'schedule' }, 'Игра отменена');
      await readPublications(signal);
    });
  }

  function repair(publicationId: string, body?: Schema['PinDecision']) {
    const send = api.command('post', '/teams/{teamId}/publications/{publicationId}/repair', {
      path: { teamId, publicationId }, body,
    });
    void run(async signal => {
      try {
        const updated = await send(signal);
        if (updated.teamId !== teamId || updated.publicationId !== publicationId) throw new ApiError(403);
        setPublications(old => old?.map(p => p.publicationId === publicationId ? updated : p));
      } catch (error) {
        if (!(error instanceof ApiError && [404, 409].includes(error.status))) throw error;
        // Never replay a decision for an old attempt against the new one.
        setPublications(undefined);
        await readPublications(signal);
        setFailure('Статус доставки изменился. Проверьте публикацию в текущем чате ещё раз.');
      }
    });
  }

  return <dialog className="captain shell" ref={dialog} aria-label={gameId ? 'Управление игрой' : 'Управление расписанием'}
    onCancel={e => { e.preventDefault(); if (!busy) back(); }}>
    <div className="shell-content cap-stack">
      <div className="cap-top">
        <button onClick={back} disabled={busy}>‹ {gameId ? 'К карточке игры' : screen.kind === 'schedule' ? 'Все игры' : 'Расписание'}</button>
        <strong>{teamName}</strong>
      </div>
      {notice && <p className="cap-notice">{notice}</p>}
      {failure && <div role="alert" ref={el => { el?.scrollIntoView(); }}>
        {failure}
        {retry && <button className="action" onClick={retry}>Повторить запрос</button>}
      </div>}
      {busy && <p role="status">Загружаем…</p>}
      <fieldset className="cap-stack" disabled={busy || !!retry}>
        {!gameId && screen.kind === 'schedule' && <>
          <h1>Управление</h1>
          {settings && <>
            <small>{shortDate(weeks[0][0])} — {shortDate(weeks.at(-1)!.at(-1)!)} · {timeZone}</small>
            <Tasks api={api} team={team} games={games} accessError={accessError} onPendingChange={setResolving}
              open={id => run(signal => manage(id, signal))} refreshGames={refresh => run(signal => afterChange(signal, refresh))} />
            <button className="action" onClick={() => show({ kind: 'catalog' })}>Найти игры</button>
            <button className="cap-primary" onClick={() => edit()}>＋ Создать вручную</button>
            <Publications items={publications} games={games} zone={timeZone} selected={publicationId}
              select={setPublicationId} repair={repair} refresh={() => run(readPublications)} />
            <div className="cap-weeks" aria-label="Недели расписания">
              {weeks.map((w, index) => <button key={w[0]} aria-pressed={currentWeek === index} onClick={() => setWeek(index)}>
                {index === 0 ? 'Эта неделя' : index === 1 ? 'Следующая' : 'С ' + shortDate(w[0])}
              </button>)}
            </div>
            {[...byDay.keys()].sort().map(day => {
              const items = byDay.get(day)!.sort((a, b) => Date.parse(a.conditions.startsAt) - Date.parse(b.conditions.startsAt));
              return <section key={day} className="cap-stack">
                <div className="cap-date"><time dateTime={day}>
                  {new Date(day).toLocaleDateString('ru-RU', { weekday: 'short', day: 'numeric', month: 'long', timeZone: 'UTC' })}
                </time>{!items.length && <small>Нет игр</small>}</div>
                {items.map(g => <article className="cap-panel cap-game" key={g.gameId}>
                  {g.status === 'DRAFT' ? <label className="cap-check">
                    <input type="checkbox" checked={selected.includes(g.gameId)} onChange={e =>
                      setSelected(e.target.checked ? [...selected, g.gameId] : selected.filter(id => id !== g.gameId))} />
                    Черновик · к публикации
                  </label> : <strong>В расписании</strong>}
                  <GameSummary game={g} games={games} />
                  {g.status === 'PUBLISHED' && g.actions.canManage && Date.parse(g.conditions.startsAt) > Date.now() &&
                    <button className="action" onClick={() => run(signal => manage(g.gameId, signal))}>Бронь и состав</button>}
                  <div className="cap-buttons">
                    {g.actions.canManage && (g.status === 'DRAFT' || Date.parse(g.conditions.startsAt) > Date.now()) &&
                      <button className="action" onClick={() => edit(g)}>Изменить</button>}
                    {g.status === 'PUBLISHED' && g.actions.canCancel && <button className="cap-error"
                      onClick={() => { setReason(''); show({ kind: 'cancel', game: g }); }}>Отменить игру</button>}
                  </div>
                </article>)}
              </section>;
            })}
            {hasIncompleteDraft && <p className="warning">Заполните недостающие поля выбранных черновиков.</p>}
            {drafts.length > 0 && <button className="cap-primary cap-preview" disabled={hasIncompleteDraft}
              onClick={preview}>Предпросмотр · {drafts.length}</button>}
          </>}
          <button className="action" onClick={() => run(load)}>Обновить расписание</button>
        </>}
        {screen.kind === 'catalog' && settings && <Catalog key={catalogRevision}
          api={api} team={team} settings={settings} games={games} weeks={weeks} accessError={accessError}
          series={series} remember={catalog.remember}
          add={addCatalogDrafts} manual={() => edit()} openPublished={game => {
            setWeek(weekOf(game));
            show({ kind: 'schedule' });
          }} />}
        {screen.kind === 'game' && <GameManagement api={api} detail={screen.detail} members={screen.members}
          rosterOpen={!!screen.rosterOpen} offers={screen.offers} offersUnavailable={screen.offersUnavailable}
          setRosterOpen={rosterOpen => {
            if (rosterOpen === !!screen.rosterOpen) return;
            rosterRequest.current?.abort();
            setScreen({ ...screen, rosterOpen, offers: undefined, offersUnavailable: false });
          }}
          submit={submit} edit={editManagedGame}
          refresh={() => run(signal => manage(screen.detail.game.gameId, signal, screen.rosterOpen))}
          cancel={() => { setReason(''); show({ kind: 'cancel', game: screen.detail.game }); }} />}
        {screen.kind === 'edit' && <GameEditor data={screen.data} save={save} serverErrors={fieldErrors} clearError={clearError}
          series={series} settings={settings} />}
        {screen.kind === 'preview' && <SchedulePreview preview={screen.preview}
          published={games.filter(g => g.status === 'PUBLISHED')} publish={publish} />}
        {screen.kind === 'cancel' && <section className="cap-panel">
          <h2>Отменить «{screen.game.conditions.title}» в «{teamName}»?</h2>
          <p>{when(screen.game.conditions.startsAt, screen.game.timeZone)} · {screen.game.timeZone} · Состав и резерв получат уведомление.</p>
          <label>Причина отмены (необязательно)<input value={reason} onChange={e => setReason(e.target.value)} /></label>
          <button className="cap-danger" onClick={() => cancel(screen.game)}>Подтвердить отмену</button>
        </section>}
      </fieldset>
    </div>
  </dialog>;
}
