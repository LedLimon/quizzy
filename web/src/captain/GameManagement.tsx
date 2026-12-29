import { useState } from 'react';
import type { Client, Schema } from '../api/client';
import { GameArt } from '../shared/GameArt';
import { Icon } from '../shared/Icon';
import { Booking } from './Booking';
import { Roster } from './Roster';
import { reveal } from './reveal';
import { GameConditions } from './SchedulePreview';
import { when } from './time';

export type ManagedDetail = Schema['GameDetail'] & {
  management: Schema['Management'];
  lineup: Schema['Lineup'];
};

export type Change = Schema['GameDetail'] | Schema['RegistrationChange'] | Schema['Queued'];
type Props = {
  inline?: boolean;
  api: Client;
  detail: ManagedDetail;
  members: Schema['Member'][];
  rosterOpen: boolean;
  setRosterOpen: (open: boolean) => void;
  offers?: Schema['SeatOffer'][];
  offersUnavailable?: boolean;
  submit: (send: (signal: AbortSignal) => Promise<Change>, kind?: 'reminder' | 'seat-offer') => void;
  edit: () => void;
  cancel: () => void;
  refresh: () => void;
};

export function GameManagement({
  api, detail, members, rosterOpen, setRosterOpen, offers, offersUnavailable, submit, edit, cancel, refresh, inline,
}: Props) {
  const { game, management, lineup } = detail;
  const { teamId, gameId, roster, conditions, timeZone, actions } = game;
  const path = { teamId, gameId };
  const [remind, setRemind] = useState(false);
  const [more, setMore] = useState(false);
  const [showConditions, setShowConditions] = useState(false);

  function selectTab(tab: 'booking' | 'roster' | 'conditions') {
    setShowConditions(tab === 'conditions');
    setRosterOpen(tab === 'roster');
    setMore(false);
    setRemind(false);
  }

  return <>
    {inline ? <small className="schedule-limits">
      Лимит {management.capacity} · Минимум {game.minToBook} · Резерв {game.waitlistEnabled ? roster.waitingCount : 'выкл.'}
    </small> : <div className="cap-overview">
      <small>{when(conditions.startsAt, timeZone)} · {timeZone}</small>
      <div className="game-heading">
        <GameArt conditions={conditions} city={game.city} />
        <h1>{conditions.title}</h1>
      </div>
      <p>Капитан · {game.captain?.displayName ?? 'Не назначен'}</p>
      <div className="cap-stats">
        <span><b>{roster.mainCount} из {roster.capacity}</b>Состав</span>
        <span><b>{game.minToBook}</b>Минимум</span>
        <span><b>{game.waitlistEnabled ? roster.waitingCount : 'Выкл.'}</b>Резерв</span>
      </div>
      <small>Желаемый лимит · {management.capacity}</small>
    </div>}
    <div className="cap-weeks">
      <button aria-pressed={!rosterOpen && !showConditions} onClick={() => selectTab('booking')}>Бронь</button>
      <button aria-pressed={rosterOpen} onClick={() => selectTab('roster')}>Состав</button>
      {inline && <button aria-pressed={showConditions} onClick={() => selectTab('conditions')}>Условия</button>}
    </div>
    {showConditions ? <GameConditions game={game} /> : rosterOpen ? <Roster compact={inline} key={game.rosterVersion} game={game} lineup={lineup} members={members}
      offers={offers} offersUnavailable={offersUnavailable}
      pass={offerId => submit(api.command('post', '/teams/{teamId}/games/{gameId}/seat-offers/{offerId}/pass', {
        path: { ...path, offerId },
      }), 'seat-offer')}
      add={body => submit(api.command('post', '/teams/{teamId}/games/{gameId}/registrations', { path, body }))}
      remove={(id, reason) => submit(api.command('delete', '/teams/{teamId}/games/{gameId}/registrations/{id}', {
        path: { ...path, id }, query: { reason },
      }))} />
      : <Booking compact={inline} key={game.version} game={game} management={management} save={body =>
        submit(api.command('put', '/teams/{teamId}/games/{gameId}/booking', { path, body }))} />}
    {(!inline || showConditions) && <button className="action" onClick={edit}>Условия, лимиты и капитан</button>}
    {inline && <div className="schedule-tools">
      {actions.canRemind && <button aria-expanded={remind} onClick={() => { setMore(false); setRemind(!remind); }}>
        <Icon name="bell" />Напомнить
      </button>}
      <button aria-expanded={more} onClick={() => { setRemind(false); setMore(!more); }}><span aria-hidden="true">•••</span>Ещё</button>
    </div>}
    {actions.canRemind && (remind ? <section ref={inline ? reveal : undefined} className="cap-panel">
      <h2>Напомнить об игре «{conditions.title}»?</h2>
      <p>Напоминание попадёт в чат «{game.teamName}». Получателей определит сервер по актуальному составу.</p>
      <button className="cap-primary" onClick={() => {
        setRemind(false);
        submit(api.command('post', '/teams/{teamId}/games/{gameId}/reminders', { path }), 'reminder');
      }}>Подтвердить отправку</button>
      <button onClick={() => setRemind(false)}>Не отправлять</button>
    </section> : !inline && <button className="action" onClick={() => setRemind(true)}>Напомнить об игре</button>)}
    {(!inline || more) && <div className="cap-stack" ref={inline ? reveal : undefined}>
      {inline && !showConditions && <button className="action" onClick={edit}>Изменить</button>}
      <button onClick={() => { setMore(false); refresh(); }}>Обновить игру</button>
      {actions.canCancel && <button className="cap-error" onClick={cancel}>Отменить игру</button>}
    </div>}
  </>;
}
