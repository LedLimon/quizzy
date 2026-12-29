// Rebuild the static Telegram headers from the Mini App artwork with
// node telegram-covers.mjs. Chromium is only needed when the artwork changes.
import { chromium } from '@playwright/test';
import { mkdir } from 'node:fs/promises';
import { fileURLToPath } from 'node:url';

const output = new URL('../backend/internal/telegram/covers/', import.meta.url);
const themes = [
  // File, label, artwork, paper, accent, optional organizer logo.
  ['club60', '60 секунд', 'timer', '#ffdfc8', '#ff8450', 'club60.svg'],
  ['jackquiz', 'Jack Quiz', 'film', '#ffe58e', '#f69438', 'jackquiz.jpg'],
  ['shakerquiz', 'Шейкер Квиз', 'music', '#e3d3ff', '#a674ff', 'shakerquiz.svg'],
  ['squiz', 'Squiz', 'bulb', '#a2ecff', '#31b7f5', 'squiz.svg'],
  ['albertparty', 'Эйнштейн Party', 'microphone', '#ffe589', '#ff9d39', 'albertparty.webp'],
  ['ligaindigo', '', 'books', '#d2c7ff', '#9577f7', 'ligaindigo.png'],
  ['quizplease', 'Квиз, плиз!', 'bulb', '#ffcde0', '#ff6194', 'quizplease.png'],
  ['bulb', 'Quizzy', 'bulb', '#d6c9ff', '#9775f7'],
  ['timer', 'Quizzy', 'timer', '#ffdfc8', '#ff8450'],
  ['books', 'Quizzy', 'books', '#a8efdc', '#3ccaa7'],
  ['music', 'Quizzy', 'music', '#ffcde0', '#ff6194'],
  ['film', 'Quizzy', 'film', '#a2ecff', '#31b7f5'],
  ['microphone', 'Quizzy', 'microphone', '#ffe589', '#ff9d39'],
];

await mkdir(output, { recursive: true });
const browser = await chromium.launch();
try {
  const page = await browser.newPage({ viewport: { width: 960, height: 240 } });
  await page.goto(new URL('src/shared/', import.meta.url).href);
  for (const [file, name, art, paper, accent, logo] of themes) {
    const wide = file === 'ligaindigo';
    await page.setContent(`<!doctype html><meta charset="utf-8"><style>
      body { margin: 0; height: 100vh; display: flex; align-items: center; gap: 30px;
        color: #261b39; background: linear-gradient(110deg, ${paper} 55%, ${accent}); }
      .brand { position: relative; margin-left: 46px; width: ${wide ? 406 : 158}px; height: 158px;
        box-sizing: border-box; padding: ${file === 'jackquiz' ? 0 : 17}px; border-radius: 40px;
        background: ${wide ? '#3d296c' : '#fff'}; box-shadow: 0 8px #261b39;
        border: 4px solid; object-fit: contain; transform: rotate(-5deg); }
      strong { font: 900 ${logo ? name.length >= 12 ? 50 : 64 : 105}px/1 "Segoe UI", sans-serif;
        letter-spacing: -.028em; margin-left: ${logo ? 0 : 100}px; position: relative; }
      .art { position: absolute; width: 280px; height: 224px; right: 24px; top: 8px; }
      svg { position: absolute; inset: 0; }
    </style>
    <svg viewBox="0 0 960 240" fill="none">
      <defs>
        <pattern id="dots" width="17" height="17" patternUnits="userSpaceOnUse">
          <circle cx="7" cy="7" r="3" fill="#261b39" opacity=".16"/>
        </pattern>
        <path id="star" d="M0 -27 Q3 -3 23 0 Q3 3 0 27 Q-3 3 -23 0 Q-3 -3 0 -27Z"
              fill="#fffdf3" stroke="#261b39" stroke-width="3.5"/>
      </defs>
      <circle cx="0" cy="0" r="145" fill="url(#dots)"/>
      <circle cx="955" cy="244" r="176" fill="url(#dots)"/>
      <circle cx="801" cy="120" r="163" fill="none" stroke="#fff" stroke-width="35" opacity=".23"/>
      <ellipse cx="806" cy="114" rx="232" ry="55" transform="rotate(-32 806 114)" stroke="#fff" stroke-width="4"/>
      <path d="M290 263l180-53 53 24 76-17" stroke="${accent}" stroke-width="14" opacity=".6"/>
      <use href="#star" transform="translate(633 54) rotate(12)"/>
      <use href="#star" transform="translate(936 191) scale(.72)"/>
      <use href="#star" transform="translate(585 180) scale(.63)"/>
      <use href="#star" transform="translate(${wide ? 508 : 250} 34) scale(.6)"/>
    </svg>
    ${logo ? `<img class="brand" src="organizers/${logo}">` : ''}
    <strong>${name}</strong>
    <img class="art" src="quiz-${art}.svg">`);
    await page.evaluate(() => Promise.all([...document.images].map(image => image.decode())));
    await page.screenshot({ path: fileURLToPath(new URL(file + '.jpg', output)), quality: 92 });
  }
} finally {
  await browser.close();
}
