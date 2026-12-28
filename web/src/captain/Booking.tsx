import { useState } from 'react';
import type { Schema } from '../api/client';
import { domain } from './form';
import { when } from './time';

const labels = {
  NOT_REQUESTED: 'Заявка не подана', REQUESTED: 'Ждём ответ',
  CONFIRMED: 'Бронь подтверждена', DECLINED: 'В брони отказано',
};

type Props = {
  game: Schema['Game'];
  management: Schema['Management'];
  save: (body: Schema['SetBooking']) => void;
};

export function Booking({ game, management, save }: Props) {
  const { bookingStatus, confirmedSeats, minToBook, roster, timeZone, version, conditions } = game;
  const { bookingDeadlineAt, bookingUpdatedAt, bookingUpdatedBy } = management;
  const [seats, setSeats] = useState(confirmedSeats?.toString() ?? '');
  const [accept, setAccept] = useState(false);
  const [declining, setDeclining] = useState(false);
  const count = seats === '' ? null : Number(seats);
  const invalid = count !== null && (!Number.isSafeInteger(count) || count < 1);
  const below = count !== null && count < minToBook;
  const declined = bookingStatus === 'DECLINED';
  const requested = bookingStatus === 'REQUESTED';
  const confirmed = bookingStatus === 'CONFIRMED';
  const minimum = confirmed ? Math.min(minToBook, roster.capacity) : minToBook;
  const missing = minimum - roster.mainCount;
  const url = conditions.organizerUrl;
  const host = url && domain(url);
  const overdue = bookingDeadlineAt && Date.parse(bookingDeadlineAt) <= Date.now();

  return <section className="cap-panel">
    <h2>{labels[bookingStatus]}</h2>
    {bookingDeadlineAt && <p>Срок заявки · {when(bookingDeadlineAt, timeZone)}</p>}
    {bookingStatus === 'NOT_REQUESTED' && (game.bookingAtRisk || overdue) &&
      <strong className="cap-urgent">Бронь под вопросом. Уточните возможность поздней заявки.</strong>}
    {confirmed && <p>{confirmedSeats === null ? 'Без фиксированного числа мест' : 'Подтверждено мест · ' + confirmedSeats}</p>}
    {bookingUpdatedAt && <small>{bookingUpdatedBy?.displayName} · {when(bookingUpdatedAt, timeZone)}</small>}
    {declined ? <p className="cap-urgent">Набор и продвижение из резерва приостановлены. Повторите заявку, перенесите или отмените игру.</p>
      : missing > 0 ? <p className="cap-urgent">До минимума не хватает {missing}.{(confirmed || requested) && ' Проверьте число мест у организатора.'}</p>
      : !requested && !confirmed && <strong className="cap-notice">Минимум набран</strong>}
    {host && <div>
      <a href={url!} target="_blank" rel="noreferrer">Открыть регистрацию ↗</a>
      <small className="cap-hint">{host} · Оформите бронь на сайте и отметьте результат здесь.</small>
    </div>}
    {!requested && !confirmed && <button className="cap-primary" onClick={() =>
      save({ expectedVersion: version, status: 'REQUESTED', confirmedSeats: null })}>
      {declined ? 'Повторная заявка отправлена' : 'Заявка отправлена'}
    </button>}
    <label>Подтверждено мест
      <input inputMode="numeric" placeholder="Без фиксированного числа" value={seats}
        onChange={event => { setSeats(event.target.value); setAccept(false); }} aria-invalid={invalid} />
    </label>
    {invalid ? <p className="cap-error">Введите целое число от 1 или оставьте поле пустым.</p> : <>
      {below && (!confirmed || count !== confirmedSeats) && <label className="cap-check">
        <input type="checkbox" checked={accept} onChange={event => setAccept(event.target.checked)} />
        Согласен на состав меньше минимума ({minToBook})
      </label>}
      {count !== null && count < roster.mainCount && count !== confirmedSeats &&
        <small>Мест меньше, чем игроков. Состав сохранится, набор приостановится.</small>}
    </>}
    <button className="action" disabled={invalid || (below && !accept) || (confirmed && count === confirmedSeats)}
      onClick={() => save({ expectedVersion: version, status: 'CONFIRMED', confirmedSeats: count,
        ...(below && { acceptBelowMinimum: true }) })}>
      {confirmed ? 'Обновить бронь' : 'Бронь подтверждена'}
    </button>
    {!declined && (declining ? <div className="cap-stack">
      <p>Приостановить набор и продвижение из резерва? Все записи сохранятся.</p>
      <button className="cap-danger" onClick={() => save({ expectedVersion: version, status: 'DECLINED', confirmedSeats: null })}>Подтвердить отказ</button>
      <button onClick={() => setDeclining(false)}>Назад</button>
    </div> : <button className="cap-error" onClick={() => setDeclining(true)}>Получен отказ</button>)}
  </section>;
}
