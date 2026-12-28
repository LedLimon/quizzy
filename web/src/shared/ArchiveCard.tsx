import { useEffect, useRef } from 'react';
import type { Schema } from '../api/client';
import { booking, organizerLink, priceText, venueAddress } from './GameCard';
import { Icon } from './Icon';

type Game = Schema['Game'];
type Participant = Schema['Participant'];

function registrationText(registration: Game['myRegistration'], personal: boolean) {
  switch (registration?.status) {
    case 'MAIN': return 'В составе';
    case 'WAITLIST': return `В резерве · №${registration.position}`;
    case 'LEFT': return personal ? 'Выписался' : undefined;
  }
}

function ParticipantName({ person }: { person: Participant }) {
  return <>{person.displayName}{person.memberId === null && person.displayName !== 'Гость' && <small> · гость</small>}</>;
}

function ResultSummary({ result }: { result: Schema['Result'] }) {
  const { score, place, totalTeams } = result;
  return (
    <ul className="archive-result-summary">
      <li>Явка · {result.attendedRegistrationIds.length}</li>
      {score !== null && <li>Баллы · {score.toLocaleString('ru-RU', { maximumFractionDigits: 20 })}</li>}
      {place !== null ? <li>{place}-е место{totalTeams !== null && ` из ${totalTeams}`}</li>
        : totalTeams !== null && <li>Всего команд · {totalTeams}</li>}
    </ul>
  );
}

export function archiveGameButtonId({ teamId, gameId }: Game, results = false) {
  return `archive-${teamId}-${gameId}${results ? '-results' : ''}`;
}

export function ArchiveCard({ game, personal, onOpen, onResults, detail, focusResults }: {
  game: Game;
  personal: boolean;
  onOpen?: () => void;
  onResults?: () => void;
  detail?: Schema['GameDetail'];
  focusResults?: boolean;
}) {
  const { conditions, timeZone, result, myRegistration } = game;
  const { snapshot } = detail ?? {};
  const lineup = snapshot?.lineup;
  const captain = snapshot ? snapshot.captain : game.captain;
  const cancelled = game.status === 'CANCELLED';
  const canEditResult = game.status === 'FINISHED' && game.canEditResult;
  const resultsHeading = useRef<HTMLHeadingElement>(null);
  const registration = registrationText(myRegistration, personal);
  const attendedIds = new Set(result?.attendedRegistrationIds);
  const attendees = lineup && [...lineup.main, ...lineup.waitlist].filter(person => attendedIds.has(person.registrationId));
  const attendance = personal && result && myRegistration && (attendedIds.has(myRegistration.registrationId)
    ? 'Был на игре' : myRegistration.status === 'MAIN' ? 'Не пришёл' : undefined);
  const time = new Intl.DateTimeFormat('ru-RU', {
    day: 'numeric', month: 'long', year: detail ? 'numeric' : undefined, hour: '2-digit', minute: '2-digit', timeZone,
  });
  const location = conditions.format === 'ONLINE' ? 'Онлайн' : [conditions.venue, venueAddress(game)].filter(Boolean).join(' · ');
  const series = [conditions.series, conditions.league, conditions.number && `Игра №${conditions.number}`, conditions.season]
    .filter(Boolean).join(' · ');
  const organizer = organizerLink(conditions.organizerUrl);
  const Heading = onOpen ? 'h3' : 'h2';

  useEffect(() => {
    if (focusResults && canEditResult) resultsHeading.current?.focus();
  }, [focusResults, canEditResult]);

  return (
    <article className="ticket archive-card" aria-labelledby={`${archiveGameButtonId(game)}-title`}>
      <div className="archive-card-main">
        <div className="archive-card-meta">
          <time dateTime={conditions.startsAt}>{time.format(new Date(conditions.startsAt))}</time>
          <span className="archive-status" data-cancelled={cancelled}>{cancelled ? 'Игра отменена' : 'Завершена'}</span>
        </div>
        <Heading id={`${archiveGameButtonId(game)}-title`}>
          {onOpen ? <button className="game-title" id={archiveGameButtonId(game)} type="button" onClick={onOpen}>
            {conditions.title}
          </button> : conditions.title}
        </Heading>
        <p className="team"><Icon name="star" size={14} />{game.teamName}</p>
        {location && <p className="ticket-detail"><Icon name="map" />{location}</p>}
        <p className="ticket-detail"><Icon name="ticket" />{priceText(conditions.price)}</p>
        {cancelled && game.cancellationReason && <p className="archive-cancellation">{game.cancellationReason}</p>}
        <div className="archive-card-summary">
          {registration && <p>Запись · {registration}</p>}
          {!detail && attendance && <p>{attendance}</p>}
          {!detail && result && <ResultSummary result={result} />}
          {canEditResult && (onResults || detail) && (
            <button type="button" className="game-text-action archive-results-link" id={archiveGameButtonId(game, true)}
              onClick={onResults ?? (() => resultsHeading.current?.focus())}>К итогам</button>
          )}
        </div>
      </div>
      {detail && <>
        <section className="archive-card-section">
          <h3>Условия игры</h3>
          <p>Часовой пояс · {timeZone}</p>
          {conditions.endsAt && <p>Окончание · <time dateTime={conditions.endsAt}>{time.format(new Date(conditions.endsAt))}</time></p>}
          {conditions.organizer && <p>Организатор · {conditions.organizer}</p>}
          {series && <p>{series}</p>}
          <p>{booking[game.bookingStatus]}</p>
          {game.confirmedSeats !== null && <p>Подтверждённых мест · {game.confirmedSeats}</p>}
          {captain && <p>Капитан · {captain.displayName}</p>}
          {conditions.instructions && <p>{conditions.instructions}</p>}
          {game.note && <p>{game.note}</p>}
          {conditions.price.sourceText && <details><summary>Исходный текст о цене</summary>{conditions.price.sourceText}</details>}
          {organizer && <a className="game-link" href={organizer.href} target="_blank" rel="noreferrer">Страница организатора · {organizer.hostname}</a>}
        </section>
        {!cancelled && <section className="archive-card-section archive-outcome" aria-labelledby={`${archiveGameButtonId(game)}-outcome`}>
          <h3 id={`${archiveGameButtonId(game)}-outcome`} tabIndex={-1} ref={resultsHeading}>Итоги игры</h3>
          {result ? <ResultSummary result={result} /> : <p>Итоги пока не внесены</p>}
          <h4>Подтверждённая явка</h4>
          {attendance && <p>{attendance}</p>}
          {!result ? <p>Явка пока не подтверждена</p> : attendees?.length ? (
            <ul>{attendees.map(person => <li key={person.registrationId}><ParticipantName person={person} /></li>)}</ul>
          ) : <p>Никто не пришёл</p>}
        </section>}
        {lineup && <section className="archive-card-section" aria-labelledby={`${archiveGameButtonId(game)}-snapshot`}>
          <h3 id={`${archiveGameButtonId(game)}-snapshot`}>Запись на момент {cancelled ? 'отмены' : 'старта'}</h3>
          <h4>Основной состав · {lineup.main.length}</h4>
          {lineup.main.length ? (
            <ul>{lineup.main.map(person => <li key={person.registrationId}><ParticipantName person={person} /></li>)}</ul>
          ) : <p>Состав был пуст</p>}
          <h4>Резерв · {lineup.waitlist.length}</h4>
          {lineup.waitlist.length ? (
            <ol>{lineup.waitlist.map(person => <li key={person.registrationId}><ParticipantName person={person} /></li>)}</ol>
          ) : <p>В резерве никого не было</p>}
        </section>}
      </>}
    </article>
  );
}
