import { useEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { ApiError } from '../api/client';
import type { Client, Schema } from '../api/client';
import { settingsApi } from '../api/settings';
import { Icon } from '../shared/Icon';
import { Preferences } from './PublicationForm';
import { ChatMessages, messagesTitle } from './Publications';
import { PublishedSettings, gameLabel } from './PublishedSettings';
import type { Edit } from './PublishedSettings';
import { CaptainPicker, TeamRoles, roles } from './TeamRoles';
import { Templates } from './Templates';
import { useCatalogSeries } from './useCatalogSeries';
import './settings.css';

type Props = {
  api: Client;
  team: Schema['Membership'];
  fromMine?: boolean;
  logout?: () => void;
  accessError: (error: unknown) => boolean;
  refreshProfile: (hide: boolean, timeZone?: string) => void;
};

const titles = {
  home: 'Настройки', preferences: 'Команда и игры', templates: 'Шаблоны',
  captains: 'Назначить капитанов', messages: messagesTitle,
  roles: 'Участники и роли', published: 'Опубликованные игры', disconnect: 'Отключить чат',
};
type Page = keyof typeof titles;
type Entry = 'home' | 'captains';
type Task = (signal: AbortSignal) => Promise<void>;

function revealError(element: HTMLDivElement | null) {
  element?.scrollIntoView({ block: 'center' });
}

export function TeamSettings(props: Props) {
  const [initial, setInitial] = useState<Entry>();
  return <>
    {!props.fromMine && <button type="button" aria-label={titles.home} aria-haspopup="dialog" onClick={() => setInitial('home')}>
      <Icon name="settings" size={23} />
    </button>}
    {props.fromMine && props.team.canChangeRoles && <button className="action settings-captains" onClick={() => setInitial('captains')}>
      <Icon name="star" />{titles.captains} · {props.team.teamName}
    </button>}
    {initial && createPortal(<SettingsDialog key={props.team.teamId} {...props} initial={initial}
      close={() => setInitial(undefined)} />, document.body)}
  </>;
}

function SettingsDialog({ api, team, accessError, refreshProfile, fromMine, logout, initial, close }: Props & { initial: Entry; close: () => void }) {
  const service = settingsApi(api, team.teamId);
  const dialog = useRef<HTMLDialogElement>(null);
  const request = useRef<AbortController | null>(null);
  const [page, setPage] = useState<Page>(initial);
  const [captainsParent, setCaptainsParent] = useState<'home' | 'roles'>('home');
  const [settings, setSettings] = useState<Schema['Settings']>();
  const [templates, setTemplates] = useState<Schema['Templates']>({ items: [] });
  const catalog = useCatalogSeries(api, team.teamId, page === 'templates', accessError);
  const [templateKey, setTemplateKey] = useState('');
  const [members, setMembers] = useState<Schema['Member'][]>();
  const memberPage = page === 'roles' || page === 'captains';
  const memberRequest = useRef<AbortController | null>(null);
  const [memberRevision, setMemberRevision] = useState(0);
  const [memberError, setMemberError] = useState('');
  const [savedList, setSavedList] = useState(0);
  const [games, setGames] = useState<Schema['Game'][]>([]);
  const [busy, setBusy] = useState(false);
  const [retry, setRetry] = useState<Task>();
  const [error, setError] = useState('');
  const [notice, setNotice] = useState('');
  const [completed, setCompleted] = useState<string[]>([]);

  function refreshMembers() {
    setMemberRevision(n => n + 1);
  }

  // GET returns a snapshot, including players discovered since the last read.
  // Never block navigation or editing while waiting for the next snapshot.
  useEffect(() => {
    if (!memberPage || retry) return;
    async function readMembers() {
      if (request.current || memberRequest.current) return;
      const controller = new AbortController();
      memberRequest.current = controller;
      const { signal } = controller;
      try {
        const people = await service.members(signal);
        if (signal.aborted) return;
        const self = people.find(m => m.memberId === team.memberId);
        if (self && self.role !== team.role) {
          refreshProfile(true);
          return;
        }
        // A connected team includes at least the caller. An empty response
        // cannot establish that previously listed members have left.
        setMembers(previous => people.length ? people : previous ?? []);
        setMemberError('');
      } catch (failure) {
        if (!signal.aborted && !accessError(failure)) setMemberError('Не удалось обновить список участников.');
      } finally {
        if (memberRequest.current === controller) memberRequest.current = null;
      }
    }
    void readMembers();
    const timer = window.setInterval(() => {
      if (!document.hidden) void readMembers();
    }, 10000);
    return () => {
      window.clearInterval(timer);
      memberRequest.current?.abort();
      memberRequest.current = null;
    };
  }, [page, memberRevision, retry, api, team.teamId, team.memberId, team.role, accessError]);

  function show(next: Page, message = '') {
    setPage(next);
    setNotice(message);
    setError('');
    setRetry(undefined);
    setCompleted([]);
    dialog.current?.scrollTo(0, 0);
  }

  async function load(next: Page, signal: AbortSignal) {
    const [config, people, series, published] = await Promise.all([
      service.read(signal),
      next === 'templates' ? service.members(signal) : undefined,
      next === 'templates' ? service.templates(signal) : undefined,
      next === 'published' ? service.published(signal) : undefined,
    ]);
    signal.throwIfAborted();
    setSettings(config);
    setMembers(people);
    setTemplates(series ?? { items: [] });
    setGames(published ?? []);
  }

  async function run(task: Task) {
    if (request.current) return;
    memberRequest.current?.abort();
    memberRequest.current = null;
    const controller = new AbortController();
    request.current = controller;
    const { signal } = controller;
    setBusy(true);
    setError('');
    setNotice('');
    setRetry(undefined);
    try {
      if (page === 'messages' && retry === task) {
        const me = await api.get('/me', {}, signal);
        if (!me.teams.some(t => t.teamId === team.teamId && t.memberId === team.memberId && t.canManageTeam)) {
          throw new ApiError(403);
        }
      }
      await task(signal);
    } catch (failure) {
      if (signal.aborted || accessError(failure)) return;
      const detail = failure instanceof ApiError ? failure.detail : undefined;
      const code = detail?.code;
      const validation = [...new Set([detail?.message ?? 'Проверьте значения полей.',
        ...(detail?.fieldErrors ?? []).map(f => f.message)])].join(' ');
      if (failure instanceof ApiError && (failure.status === 409 || (page === 'published' && failure.status === 422))) {
        const message = failure.status === 422 ? validation
          : code === 'LAST_ADMIN' ? 'Нельзя снять последнего администратора. Назначьте другого.'
          : code === 'WAITLIST_NOT_EMPTY' ? 'В резерве есть игроки. Отключение отменено.'
          : code === 'CAPACITY_BELOW_ROSTER' ? 'Лимит меньше текущего состава.'
          : code === 'PIN_TOO_LARGE' ? 'Сообщение не помещается. Сократите текст или скройте часть полей.'
          : page === 'captains' ? 'Список изменился. Ваши изменения не применены. Проверьте роли и повторите выбор.'
          : 'Данные изменились. Проверьте актуальные значения и подтвердите изменения заново.';
        // Discard the stale version and selected dates before allowing a new intent.
        if (memberPage) {
          setMembers(undefined);
          setError(message);
          refreshMembers();
          return;
        }
        const next = page === 'disconnect' ? 'home' : page;
        setSettings(undefined);
        setPage(next);
        const reload: Task = async signal => {
          await load(next, signal);
          setError(message);
        };
        try {
          await reload(signal);
        } catch (readError) {
          if (signal.aborted || accessError(readError)) return;
          setError('Данные изменились. Не удалось загрузить актуальные значения.');
          setRetry(() => reload);
        }
      } else if (failure instanceof ApiError && failure.status === 422) {
        setError(validation);
      } else {
        setError('Нет подтверждения от сервера. Повторите запрос.');
        setRetry(() => task);
      }
    } finally {
      if (request.current === controller) {
        request.current = null;
        setBusy(false);
      }
    }
  }

  function go(next: Page) {
    if (next === 'captains') setCaptainsParent(page === 'roles' ? 'roles' : 'home');
    show(next);
    setTemplateKey('');
    setSettings(undefined);
    setMemberError('');
    if (next === 'roles' || next === 'captains' || next === 'messages') return;
    void run(signal => load(next, signal));
  }
  const parent = page === initial ? undefined : page === 'captains' ? captainsParent : 'home';
  function back() {
    if (parent) go(parent);
    else close();
  }

  useEffect(() => {
    const modal = dialog.current!;
    modal.showModal();
    go(initial);
    return () => {
      request.current?.abort();
      request.current = null;
      modal.close();
    };
  }, []);

  function save(body: Schema['EditSettings']) {
    const send = service.save(body);
    void run(async signal => {
      const updated = await send(signal);
      signal.throwIfAborted();
      if (body.disconnect) {
        close();
        refreshProfile(true);
        return;
      }
      setSettings(updated);
      show('home', 'Настройки сохранены для новых игр');
      refreshProfile(false, updated.timeZone);
    });
  }

  function changeRole(id: string, change: Schema['RoleChange']) {
    const send = service.role(id, change);
    void run(async signal => {
      const updated = await send(signal);
      signal.throwIfAborted();
      if (team.memberId === id) {
        close();
        refreshProfile(true);
        return;
      }
      setMembers(previous => previous?.map(m => m.memberId === id ? updated : m));
      show('roles', 'Роль изменена');
    });
  }

  function saveCaptains(body: Schema['CaptainChanges']) {
    const send = service.captains(body);
    void run(async signal => {
      const { items } = await send(signal);
      signal.throwIfAborted();
      const updated = new Map(items.map(m => [m.memberId, m]));
      setMembers(previous => previous?.map(m => updated.get(m.memberId) ?? m));
      setSavedList(n => n + 1);
      show('captains', 'Список капитанов сохранён');
    });
  }

  function saveTemplate(key: string, body: Schema['SaveTemplate']) {
    setTemplateKey(key);
    const send = service.template(key, body);
    void run(async signal => {
      const result = await send(signal);
      show('home', 'Шаблон «' + result.series + '» сохранён');
    });
  }

  function apply(edits: Edit[]) {
    const commands = edits.map(({ game, fields }) => service.edit(game, fields));
    setCompleted([]);
    // A retry resumes at the first unconfirmed request with its original idempotency key.
    let index = 0;
    void run(async signal => {
      while (index < commands.length) {
        await commands[index](signal);
        signal.throwIfAborted();
        index++;
        setCompleted(edits.slice(0, index).map(edit => gameLabel(edit.game)));
      }
      show('home', 'Обновлено игр — ' + index);
      refreshProfile(false);
      setSettings(undefined);
      const reload: Task = signal => load('home', signal);
      try {
        await reload(signal);
      } catch (error) {
        if (signal.aborted || accessError(error)) return;
        setError('Игры сохранены. Не удалось обновить состояние бота.');
        setRetry(() => reload);
      }
    });
  }

  return <dialog ref={dialog} className="captain shell team-settings" aria-label="Настройки команды"
    onCancel={e => { e.preventDefault(); if (!busy) back(); }}>
    <div className="shell-content cap-stack">
      <div className="cap-top">
        <button disabled={busy} onClick={back}>‹ {parent ? titles[parent] : fromMine ? 'Мои игры' : 'Все игры'}</button>
        <strong>{team.teamName}</strong>
      </div>
      <h1>{titles[page]}</h1>
      {notice && <p className="cap-notice" role="status">{notice}</p>}
      {busy && <p role="status">Загружаем…</p>}
      {error && <div role="alert" key={error} ref={revealError}>
        {error}
        {retry && <button className="action" onClick={() => run(retry)}>Повторить запрос</button>}
      </div>}
      {completed.length > 0 && <p>Уже обновлены · {completed.join(' • ')}</p>}
      {page === 'messages' && <fieldset className="cap-stack" disabled={busy || !!retry}>
        <ChatMessages api={api} team={team} accessError={accessError} run={run} />
      </fieldset>}
      {memberPage && <fieldset className="cap-stack" disabled={busy || !!retry}>
        <small>Telegram может показать не всех участников чата.</small>
        {memberError && <p role="status">{memberError}</p>}
        {!members && <>
          {!memberError && <p role="status">Загружаем участников…</p>}
          <button className="action" onClick={refreshMembers}>Обновить список</button>
        </>}
        {members && page === 'roles' && <>
          {team.canChangeRoles && <button className="cap-primary" onClick={() => go('captains')}>{titles.captains}</button>}
          <TeamRoles team={team} members={members} save={changeRole} />
          <button className="action" onClick={refreshMembers}>Обновить список</button>
        </>}
        {members && page === 'captains' && team.canChangeRoles && <CaptainPicker key={savedList}
          members={members} refresh={refreshMembers} save={saveCaptains} />}
      </fieldset>}
      {settings && <fieldset className="cap-stack" disabled={busy || !!retry}>
        {page === 'home' && <>
          <p className="settings-context">{roles[team.role]} · {settings.city} · {settings.timeZone}</p>
          <div className="cap-panel settings-links">
            <button onClick={() => go('preferences')}><Icon name="map" />{titles.preferences}</button>
            <button onClick={() => go('templates')}><Icon name="ticket" />{titles.templates}</button>
            <button onClick={() => go('published')}><Icon name="calendar" />{titles.published}</button>
            <button onClick={() => go('messages')}><Icon name="message" />{titles.messages}</button>
            <button onClick={() => go('roles')}><Icon name="people" />{titles.roles}</button>
            {team.canChangeRoles && <button onClick={() => go('captains')}><Icon name="star" />{titles.captains}</button>}
          </div>
          {team.canDisconnect && <button className="cap-error" onClick={() => show('disconnect')}>Отключить чат</button>}
        </>}
        {page === 'preferences' && <Preferences settings={settings} save={save} />}
        {page === 'templates' && <Templates templates={templates.items} members={members ?? []} initialKey={templateKey}
          settings={settings} series={[...(templates.history ?? []), ...catalog.rows]} save={saveTemplate} />}
        {page === 'published' && <PublishedSettings defaults={settings.defaults} games={games} apply={apply} />}
        {page === 'disconnect' && team.canDisconnect && <section className="cap-panel">
          <h2>Отключить «{team.teamName}»?</h2>
          <p>Бот перестанет обновлять публикации и отправлять уведомления. Команда исчезнет из приложения у всех участников.</p>
          <button className="action" onClick={back}>Оставить подключённым</button>
          <button className="cap-danger" onClick={() => save({ expectedVersion: settings.version, disconnect: true })}>
            Подтвердить отключение
          </button>
        </section>}
      </fieldset>}
      {page === 'home' && logout && <button type="button" className="settings-logout" onClick={logout}>
        <Icon name="logout" />Выйти
      </button>}
    </div>
  </dialog>;
}
