import { expect, test } from 'vitest';
import { organizerLogo } from './logo';
import albertparty from './albertparty.webp';
import club60 from './club60.svg';
import jackquiz from './jackquiz.jpg';
import ligaindigo from './ligaindigo.png';
import quizplease from './quizplease.png';
import shakerquiz from './shakerquiz.svg';
import squiz from './squiz.svg';

test.each([
  ['60 секунд', club60],
  ['Шейкер Квиз', shakerquiz],
  ['Squiz', squiz],
  ['Эйнштейн Party', albertparty],
  ['Лига Индиго', ligaindigo],
  ['Jack Quiz', jackquiz],
  ['Квиз, плиз!', quizplease],
  ['  ШЕЙКЕР  квиз ', shakerquiz],
  ['Shaker Quiz', shakerquiz],
  ['Сквиз', squiz],
  ['Эйнштейн Пати', albertparty],
])('selects the local logo for %s', (name, logo) => {
  expect(organizerLogo(name, 'Санкт-Петербург')).toBe(logo);
});

test('only uses the SPB edition of Jack Quiz for Saint Petersburg', () => {
  expect(organizerLogo('Jack Quiz', 'СПб')).toBe(jackquiz);
  expect(organizerLogo('Jack Quiz', 'Москва')).toBeUndefined();
  expect(organizerLogo('Jack Quiz')).toBeUndefined();
});

test('leaves missing and unrelated organizers without a brand', () => {
  expect(organizerLogo(null)).toBeUndefined();
  expect(organizerLogo('Squiz Junior')).toBeUndefined();
});
