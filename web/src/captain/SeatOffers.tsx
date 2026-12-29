import { useState } from 'react';
import type { Schema } from '../api/client';

type Props = {
  items: Schema['SeatOffer'][];
  waitlist: Schema['Lineup']['waitlist'];
  canManage: boolean;
  unavailable?: boolean;
  pass: (offerId: string) => void;
};

export function SeatOffers({ items, waitlist, canManage, unavailable, pass }: Props) {
  const [selected, setSelected] = useState<string>();
  const waiting = new Map(waitlist.map((player, index) => [player.registrationId, { player, index }]));
  const offers = items.flatMap(offer => {
    const entry = waiting.get(offer.registrationId);
    return entry ? [{ ...offer, name: offer.guestName ?? entry.player.displayName, position: entry.index + 1 }] : [];
  });

  if (!offers.length) return null;

  return <section className="cap-panel" aria-label="Ожидают ответа">
    <h2>Ожидают ответа · {offers.length}</h2>
    <small>Места удерживаются до ответа, решения капитана или начала игры.</small>
    {offers.map(({ offerId, name, position, guestName, responsibleName, canPass }) => <article key={offerId} className="cap-stack">
      <div>
        <strong>{position}. {name}{guestName && <small> · легионер</small>}</strong>
        {guestName && <div><small>{responsibleName ? `За легионера отвечает ${responsibleName}` :
          'Ответственный за легионера не назначен'}</small></div>}
      </div>
      {canManage && canPass && !unavailable && (selected === offerId ? <div className="cap-stack">
        <p>Передать место следующему в очереди? Приглашение для «{name}» закроется.</p>
        <button className="cap-danger" onClick={() => { setSelected(undefined); pass(offerId); }}>Подтвердить передачу</button>
        <button onClick={() => setSelected(undefined)}>Продолжить ждать</button>
      </div> : <button className="action" aria-label={'Передать место · ' + name} onClick={() => setSelected(offerId)}>
        Передать следующему
      </button>)}
    </article>)}
  </section>;
}
