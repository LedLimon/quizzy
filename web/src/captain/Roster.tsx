import { useEffect, useState } from 'react';
import type { Schema } from '../api/client';
import { ParticipantName } from '../shared/ParticipantName';
import { reveal } from './reveal';
import { SeatOffers } from './SeatOffers';

const reasons = {
  BY_REQUEST: 'По просьбе игрока',
  DUPLICATE: 'Повторная запись', OTHER: 'Другая причина',
};
export type Reason = keyof typeof reasons;

function removalLabel(displayName: string, memberId: string | null) {
  return memberId === null ? `Снять легионера «${displayName}»` : `Снять ${displayName}`;
}

type Props = {
  compact?: boolean;
  game: Schema['Game'];
  lineup: Schema['Lineup'];
  members: Schema['Member'][];
  offers?: Schema['SeatOffer'][];
  offersUnavailable?: boolean;
  pass: (offerId: string) => void;
  add: (body: Schema['AddRegistration']) => void;
  remove: (id: string, reason: Reason) => void;
};

export function Roster({ game, lineup, members, offers, offersUnavailable, pass, add, remove, compact }: Props) {
  const [adding, setAdding] = useState(!compact);
  const [selected, setSelected] = useState('');
  const [reason, setReason] = useState<Reason | ''>('');
  const [guest, setGuest] = useState(false);
  const [name, setName] = useState('');
  const [member, setMember] = useState('');
  const [inviter, setInviter] = useState('');
  const { availableSeats, canWaitlist } = game.roster;
  const paused = game.bookingStatus === 'DECLINED';
  const registered = new Set([...lineup.main, ...lineup.waitlist].map(p => p.memberId));
  const offered = new Set(offers?.map(offer => offer.registrationId));
  const withPositions = (players: Schema['Lineup']['waitlist']) => players.map((player, index) => ({ player, index }));
  const entries = {
    main: withPositions(lineup.main),
    waitlist: withPositions(lineup.waitlist).filter(({ player }) => !offered.has(player.registrationId)),
  };
  const available = members.filter(m => !registered.has(m.memberId));
  const selectedMember = available.find(m => m.memberId === member)?.memberId;
  const selectedInviter = members.find(m => m.memberId === inviter)?.memberId;
  useEffect(() => {
    if (!selectedMember) setMember('');
    if (!selectedInviter) setInviter('');
  }, [selectedMember, selectedInviter]);
  const options = (people: Schema['Member'][]) => people.map(m =>
    <option key={m.memberId} value={m.memberId}>{m.displayName}</option>);

  return <>
    {offersUnavailable && <p role="status">Не удалось обновить приглашения. Обновите игру.</p>}
    {!offers && !offersUnavailable && <p role="status">Загружаем приглашения…</p>}
    {offers && <SeatOffers items={offers} waitlist={lineup.waitlist} canManage={game.actions.canManage}
      unavailable={offersUnavailable} pass={pass} />}
    {(['main', 'waitlist'] as const).map(key => <section key={key} className="cap-panel cap-lineup">
      {compact && key === 'waitlist' && !entries.waitlist.length
        ? <small>{game.waitlistEnabled ? 'Резерв пуст' : 'Резерв выключен'}</small>
        : <h2>{key === 'main' ? 'Основной состав' : 'Резерв'} · {entries[key].length}</h2>}
      {entries[key].map(({ player: { registrationId, displayName, memberId }, index: i }) => <div key={registrationId}>
        <div className="cap-row">
          <span>{i + 1}. {compact && <b className="schedule-avatar" aria-hidden="true" data-initial={Array.from(displayName)[0]} />}<ParticipantName displayName={displayName} memberId={memberId} /></span>
          <button className="cap-error" aria-label={removalLabel(displayName, memberId)} onClick={() => {
            setSelected(registrationId);
            setReason('');
          }}>{compact ? '•••' : 'Снять'}</button>
        </div>
        {selected === registrationId && <div ref={compact ? reveal : undefined} className="cap-stack">
          <label>Причина снятия
            <select value={reason} onChange={e => setReason(e.target.value as Reason)}>
              <option value="">Выберите причину</option>
              {Object.entries(reasons).map(([v, label]) => <option key={v} value={v}>{label}</option>)}
            </select>
          </label>
          <p>{removalLabel(displayName, memberId)} с игры «{game.conditions.title}»? Бронь останется без изменений.</p>
          <button className="cap-danger" disabled={!reason} onClick={() => reason && remove(registrationId, reason)}>Подтвердить снятие</button>
          <button onClick={() => setSelected('')}>Оставить в списке</button>
        </div>}
      </div>)}
    </section>)}
    {paused ? <p>Добавление и продвижение из резерва приостановлены.</p>
      : availableSeats === 0 && !canWaitlist ? <p>{game.waitlistEnabled ? 'Запись закрыта.' : 'Свободных мест нет. Резерв выключен.'}</p>
      : <section className="cap-panel">
        {compact ? <button className="cap-primary" aria-expanded={adding} onClick={() => setAdding(!adding)}>
          {adding ? 'Свернуть' : canWaitlist ? '＋ Добавить в резерв' : '＋ Добавить в состав'}
        </button> : <h2>Добавить в {canWaitlist ? 'резерв' : 'состав'}</h2>}
        {adding && <>
          <div className="cap-weeks">
            <button aria-pressed={!guest} onClick={() => setGuest(false)}>Участник</button>
            <button aria-pressed={guest} onClick={() => setGuest(true)}>Легионер</button>
          </div>
          {guest ? <>
            <label>Имя легионера<input value={name} onChange={e => setName(e.target.value)} /></label>
            <label>Кто пригласил
              <select value={selectedInviter ?? ''} onChange={e => setInviter(e.target.value)}>
                <option value="">Не указан</option>{options(members)}
              </select>
            </label>
          </> : <label>Участник команды
            <select value={selectedMember ?? ''} onChange={e => setMember(e.target.value)}>
              <option value="">Выберите участника</option>{options(available)}
            </select>
          </label>}
          <button ref={compact ? reveal : undefined} className="cap-primary" disabled={guest ? !name.trim() : !selectedMember}
            onClick={() => {
              if (guest) add({ guestName: name.trim(), invitedBy: selectedInviter });
              else if (selectedMember) add({ memberId: selectedMember });
            }}>
            {guest ? 'Записать легионера' : 'Записать участника'}
          </button>
        </>}
      </section>}
  </>;
}
