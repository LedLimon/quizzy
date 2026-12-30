import { useEffect, useRef, useState } from 'react';
import { createRoot } from 'react-dom/client';
import type { Schema } from '../src/api/client';
import { App } from '../src/app/App';
import { roles } from '../src/captain/TeamRoles';
import profile from '../../contracts/examples/me.json';
import { batch, demoFetch, setRole } from './api';
import { message } from './message';
import { matches, north, publications, teams } from './model';
import { allocate, answer, chatAction } from './roster';
import { displayValue, localTime } from '../src/captain/time';
import '../src/app/styles.css';
import './prototype.css';

const covers = import.meta.glob<string>('../../backend/internal/telegram/covers/*.jpg', {
  eager: true, import: 'default', query: '?url',
});
const events = { activated: new Set<() => void>(), deactivated: new Set<() => void>() };
window.Telegram = { WebApp: {
  initData: 'demo', ready() {},
  onEvent: (name, fn) => events[name].add(fn), offEvent: (name, fn) => events[name].delete(fn),
} };
setRole('CAPTAIN');
matches.forEach(allocate);

// Keep the existing links to the archive and editor without adding demo routes to the Mini App.
function openExample() {
  const results = location.hash === '#results';
  if (!results && location.hash !== '#archive') return;
  const root = document.querySelector('.demo-app')!;
  const observer = new MutationObserver(() => {
    const button = root.querySelector<HTMLButtonElement>('.player-game-view button:last-child');
    if (!button) return;
    if (button.getAttribute('aria-pressed') === 'false') button.click();
    else if (results && !root.querySelector('.archive-results-link')) return;
    else {
      observer.disconnect();
      if (results) root.querySelector<HTMLButtonElement>('.archive-results-link')?.click();
    }
  });
  observer.observe(root, { subtree: true, childList: true });
  return () => observer.disconnect();
}

function Chat({ teamId, select, open }: { teamId: string; select: (value: string) => void; open: () => void }) {
  const [notice, setNotice] = useState('');
  const scroll = useRef<HTMLDivElement>(null);
  const items = publications.filter(p => p.teamId === teamId);
  const invitations = matches.filter(m => m.game.teamId === teamId).flatMap(m =>
    m.offers.filter(o => o.canRespond).map(offer => ({ m, offer })));
  useEffect(() => { scroll.current?.scrollTo(0, 0); }, [teamId, items.length]);
  useEffect(() => {
    if (!notice) return;
    const timer = setTimeout(() => setNotice(''), 3500);
    return () => clearTimeout(timer);
  }, [notice]);

  function change(text: string) {
    setNotice(text);
    events.deactivated.forEach(fn => fn());
    events.activated.forEach(fn => fn());
    render();
  }

  return <section className="demo-chat" aria-label="Чат команды в Telegram">
    <header>
      <svg width="34" height="34" viewBox="0 0 34 34" aria-hidden="true">
        <circle cx="17" cy="17" r="17" fill="#229ED9" />
        <path fill="white" d="M7 16 25 9Q26 9 25 12L22 25Q21 26 19 24L14 20 21 13 12 19 7 17Z" />
      </svg>
      <strong>Telegram</strong>
      <select aria-label="Чат команды" value={teamId} onChange={e => { setNotice(''); select(e.target.value); }}>
        {teams.map(t => <option key={t.teamId} value={t.teamId}>{t.teamName}</option>)}
      </select>
    </header>
    <div className="demo-feed" ref={scroll}>
      {invitations.map(({ m, offer }) => <article className="post-preview" key={offer.offerId}>
        <div className="demo-author">Quizzy <small>бот</small></div>
        <p>{offer.responsibleName}, освободилось место! Подтверди {offer.guestName
          ? 'участие легионера «' + offer.guestName + '»' : 'своё участие'}.</p>
        <p><strong>{m.game.conditions.title}</strong> · {displayValue(localTime(m.game.conditions.startsAt, m.game.timeZone))}</p>
        <button className="post-app" onClick={open}>Открыть расписание</button>
        <div className="post-actions">
          <button className="post-app" onClick={() => change(answer(m, offer, true))}>Подтверждаю</button>
          <button className="post-app" onClick={() => change(answer(m, offer, false))}>Не смогу</button>
        </div>
      </article>)}
      {items.map(p => {
        const games = batch(p.gameIds);
        const { pinCards } = message(games);
        return <article className="post-preview" key={p.publicationId}>
          <div className="demo-author">Quizzy <small>бот · №{p.delivery.messageId}</small></div>
          {pinCards.map(({ lines, cover, buttons }, i) => <div key={i} className="post-game">
            {cover && <img alt="" width="960" height="240" src={covers['../../backend/internal/telegram/covers/' + cover + '.jpg']} />}
            <div className="post-copy">{lines.map(({ bold, text }, index) =>
              <p key={index}>{bold && <strong>{bold}</strong>}{text}</p>)}</div>
            {!!buttons?.length && <div className="post-actions">{buttons.map(label =>
              <button key={label} className="post-app" onClick={() => change(chatAction(games[i], label !== 'Выписаться'))}>{label}</button>)}</div>}
          </div>)}
          <button className="post-app" onClick={open}>Мои игры ↗</button>
        </article>;
      })}
    </div>
    {notice && <p className="demo-notice" role="status">{notice}</p>}
  </section>;
}

function Prototype() {
  const [dark, setDark] = useState(matchMedia('(prefers-color-scheme: dark)').matches);
  const [chat, setChat] = useState(false);
  const [teamId, select] = useState(north.teamId);
  const [session, restart] = useState(0);
  const [example, navigate] = useState(location.hash);
  useEffect(() => {
    const onHash = () => { setChat(false); navigate(location.hash); };
    window.addEventListener('hashchange', onHash);
    return () => window.removeEventListener('hashchange', onHash);
  }, []);
  useEffect(() => {
    document.documentElement.style.colorScheme = dark ? 'dark' : 'light';
  }, [dark]);
  useEffect(openExample, [example]);
  const activeTeam = teams.find(t => t.teamId === teamId) ?? teams[0];
  const theme = dark ? 'Светлая тема' : 'Тёмная тема';
  function open() {
    setChat(false);
    if (location.hash) location.hash = '';
    restart(n => n + 1);
  }
  return <div className="demo" data-chat={chat}>
    <header className="demo-tools">
      <strong>Прототип</strong>
      <span>Роль в «Севере»</span>
      <select aria-label="Роль в команде Север" value={north.role} disabled={!teams.includes(north)}
        onChange={event => { setRole(event.target.value as Schema['Role']); open(); }}>
        {Object.entries(roles).map(([role, label]) => <option key={role} value={role}>{label}</option>)}
      </select>
      <button className="demo-switch" onClick={() => setChat(!chat)}>{chat ? 'Mini App' : 'Telegram'}</button>
      <button aria-label={theme} title={theme} onClick={() => setDark(!dark)}>
        <svg width="21" height="21" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" aria-hidden="true">
          {dark ? <><circle cx="12" cy="12" r="4" /><path d="M12 2v2m0 16v2M2 12h2m16 0h2M5 5l1 1m12 12 1 1M5 19l1-1M18 6l1-1" /></>
            : <path d="M21 13a9 9 0 1 1-10-10 8 8 0 0 0 10 10Z" />}
        </svg>
      </button>
      <button aria-label="Сбросить прототип" title="Сбросить прототип" onClick={() => location.reload()}>
        <svg width="21" height="21" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" aria-hidden="true">
          <path d="M4 10a8 8 0 1 1 1 7M4 4v6h6" />
        </svg>
      </button>
    </header>
    <div className="demo-windows">
      <section className="demo-app" aria-label="Mini App Quizzy"><App key={example + session} /></section>
      <Chat teamId={activeTeam.teamId} select={select} open={() => { profile.suggestedTeamId = activeTeam.teamId; open(); }} />
    </div>
  </div>;
}

const root = createRoot(document.getElementById('prototype')!);
function render() { root.render(<Prototype />); }
window.fetch = demoFetch(render);
render();
