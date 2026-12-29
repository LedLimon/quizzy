import type { Schema } from '../api/client';
import { organizerLogo } from './organizers/logo';
import books from './quiz-books.svg';
import bulb from './quiz-bulb.svg';
import film from './quiz-film.svg';
import microphone from './quiz-microphone.svg';
import music from './quiz-music.svg';
import timer from './quiz-timer.svg';

export type GameIcon = Schema['GameIcon'];

export const illustrations = {
  bulb: { src: bulb, label: 'Лампочка' },
  timer: { src: timer, label: 'Секундомер' },
  music: { src: music, label: 'Пластинка' },
  film: { src: film, label: 'Хлопушка' },
  books: { src: books, label: 'Книги' },
  microphone: { src: microphone, label: 'Микрофон' },
} satisfies Record<GameIcon, { src: string; label: string }>;

export const iconKeys = Object.keys(illustrations) as GameIcon[];

type Props = {
  conditions: Pick<Schema['Conditions'], 'organizer' | 'icon'>;
  city?: string;
};

export function GameArt({ conditions: { organizer, icon }, city }: Props) {
  const logo = !icon && organizerLogo(organizer, city);
  if (logo) {
    return <span className="game-art game-logo">
      <img src={logo} alt={organizer ?? ''} />
    </span>;
  }
  return <img className="game-art" src={illustrations[icon ?? 'bulb'].src} alt="" />;
}
