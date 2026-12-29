import albertparty from './albertparty.webp';
import club60 from './club60.svg';
import jackquiz from './jackquiz.jpg';
import ligaindigo from './ligaindigo.png';
import quizplease from './quizplease.png';
import shakerquiz from './shakerquiz.svg';
import squiz from './squiz.svg';

const logos = new Map([
  ['60 секунд', club60],
  ['шейкер квиз', shakerquiz],
  ['shaker quiz', shakerquiz],
  ['squiz', squiz],
  ['сквиз', squiz],
  ['эйнштейн party', albertparty],
  ['эйнштейн пати', albertparty],
  ['лига индиго', ligaindigo],
  ['квиз, плиз!', quizplease],
]);

export function organizerLogo(organizer: string | null, city?: string) {
  if (!organizer) return;
  const name = organizer.trim().replace(/\s+/g, ' ').toLocaleLowerCase('ru');
  if (name === 'jack quiz') {
    // The local chapter's logo includes the letters SPB.
    return /^(санкт-петербург|спб)$/i.test(city?.trim() ?? '') ? jackquiz : undefined;
  }
  return logos.get(name);
}
