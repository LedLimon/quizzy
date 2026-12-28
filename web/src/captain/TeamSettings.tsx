import { useEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { ApiError } from '../api/client';
import type { Client, Schema } from '../api/client';
import { settingsApi } from '../api/settings';
import { Icon } from '../shared/Icon';
import { Preferences } from './PublicationForm';
import { PublishedSettings, gameLabel } from './PublishedSettings';
import type { Edit } from './PublishedSettings';
import { Delivery } from './SchedulePreview';
import { TeamRoles, roles } from './TeamRoles';
import { Templates } from './Templates';
import './settings.css';

type Props = {
  api: Client;
  team: Schema['Membership'];
  accessError: (error: unknown) => boolean;
  refreshProfile: (hide: boolean, timeZone?: string) => void;
};

const titles = {
  home: 'Настройки', preferences: 'Команда и игры', templates: 'Шаблоны',
  roles: 'Участники и роли', published: 'Опубликованные игры', disconnect: 'Отключить чат',
};
type Page = keyof typeof titles;
type Task = (signal: AbortSignal) => Promise<void>;

export function TeamSettings(props: Props) {
  const [open, setOpen] = useState(false);
  return <>
    <button className="action" onClick={() => setOpen(true)}>
      <svg aria-hidden="true" width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor"
        strokeWidth="2" strokeLinecap="round"><path d="M3 7h3m6 0h9M3 17h9m6 0h3" />
        <circle cx="9" cy="7" r="3" /><circle cx="15" cy="17" r="3" /></svg>
      Настройки
    </button>
    {open && createPortal(<SettingsDialog {...props} close={() => setOpen(false)} />, document.body)}
  </>;
}

function SettingsDialog({ api, team, accessError, refreshProfile, close }: Props & { close: () => void }) {
  const service = settingsApi(api, team.teamId);
  const dialog = useRef<HTMLDialogElement>(null);
  const request = useRef<AbortController | null>(null);
  const [page, setPage] = useState<Page>('home');
  const [settings, setSettings] = useState<Schema['Settings']>();
  const [templates, setTemplates] = useState<Schema['Template'][]>([]);
  const [templateKey, setTemplateKey] = useState('');
  const [members, setMembers] = useState<Schema['Member'][]>([]);
  const [games, setGames] = useState<Schema['Game'][]>([]);
  const [busy, setBusy] = useState(false);
  const [retry, setRetry] = useState<Task>();
  const [error, setError] = useState('');
  const [notice, setNotice] = useState('');
  const [completed, setCompleted] = useState<string[]>([]);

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
      next === 'templates' || next === 'roles' ? service.members(signal) : undefined,
      next === 'templates' ? service.templates(signal) : undefined,
      next === 'published' ? service.published(signal) : undefined,
    ]);
    signal.throwIfAborted();
    setSettings(config);
    setMembers(people?.items ?? []);
    setTemplates(series?.items ?? []);
    setGames(published ?? []);
  }

  async function run(task: Task) {
    if (request.current) return;
    const controller = new AbortController();
    request.current = controller;
    const { signal } = controller;
    setBusy(true);
    setError('');
    setNotice('');
    setRetry(undefined);
    try {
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
          : code === 'PIN_TOO_LARGE' ? 'Закреп не помещается. Сократите текст или скройте часть полей.'
          : page === 'home' ? 'Статус закрепа изменился. Проверьте доставку ещё раз.'
          : 'Данные изменились. Проверьте актуальные значения и подтвердите изменения заново.';
        // Discard the stale version, selected dates and any pin decision before allowing a new intent.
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
    show(next);
    setTemplateKey('');
    setSettings(undefined);
    void run(signal => load(next, signal));
  }
  function back() {
    if (page === 'home') close();
    else go('home');
  }

  useEffect(() => {
    const modal = dialog.current!;
    modal.showModal();
    go('home');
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
      setMembers(members.map(m => m.memberId === id ? updated : m));
      show('roles', 'Роль изменена');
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

  function repair(body?: Schema['PinDecision']) {
    const send = service.repair(body);
    void run(async signal => {
      const pin = await send(signal);
      setSettings(current => current && { ...current, pin });
    });
  }

  return <dialog ref={dialog} className="captain shell team-settings" aria-label="Настройки команды"
    onCancel={e => { e.preventDefault(); if (!busy) back(); }}>
    <div className="shell-content cap-stack">
      <div className="cap-top">
        <button disabled={busy} onClick={back}>‹ {page === 'home' ? 'Все игры' : 'Настройки'}</button>
        <strong>{team.teamName}</strong>
      </div>
      <h1>{titles[page]}</h1>
      {notice && <p className="cap-notice" role="status">{notice}</p>}
      {busy && <p role="status">Загружаем…</p>}
      {error && <div role="alert" ref={el => { el?.scrollIntoView({ block: 'center' }); }}>
        {error}
        {retry && <button className="action" onClick={() => run(retry)}>Повторить запрос</button>}
      </div>}
      {completed.length > 0 && <p>Уже обновлены · {completed.join(' • ')}</p>}
      {settings && <fieldset className="cap-stack" disabled={busy || !!retry}>
        {page === 'home' && <>
          <p className="settings-context">{roles[team.role]} · {settings.city} · {settings.timeZone}</p>
          <div className="cap-panel settings-links">
            <button onClick={() => go('preferences')}><Icon name="map" />{titles.preferences}</button>
            <button onClick={() => go('templates')}><Icon name="ticket" />{titles.templates}</button>
            <button onClick={() => go('published')}><Icon name="calendar" />{titles.published}</button>
            <button onClick={() => go('roles')}><Icon name="star" />{titles.roles}</button>
          </div>
          <Delivery key={settings.pin.review?.jobId + ':' + settings.pin.review?.attempt}
            pin={settings.pin} zone={settings.timeZone} repair={repair} refresh={() => go('home')} />
          {team.canDisconnect && <button className="cap-error" onClick={() => show('disconnect')}>Отключить чат</button>}
        </>}
        {page === 'preferences' && <Preferences settings={settings} save={save} />}
        {page === 'templates' && <Templates templates={templates} members={members} initialKey={templateKey}
          defaults={settings.defaults} save={saveTemplate} />}
        {page === 'roles' && <TeamRoles team={team} members={members} save={changeRole} />}
        {page === 'published' && <PublishedSettings defaults={settings.defaults} games={games} apply={apply} />}
        {page === 'disconnect' && team.canDisconnect && <section className="cap-panel">
          <h2>Отключить «{team.teamName}»?</h2>
          <p>Бот перестанет обновлять закреп и отправлять уведомления. Команда исчезнет из приложения у всех участников.</p>
          <button className="action" onClick={back}>Оставить подключённым</button>
          <button className="cap-danger" onClick={() => save({ expectedVersion: settings.version, disconnect: true })}>
            Подтвердить отключение
          </button>
        </section>}
      </fieldset>}
    </div>
  </dialog>;
}
