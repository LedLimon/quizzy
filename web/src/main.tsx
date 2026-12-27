import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import { App } from './app/App';
import { createDemoLoader } from './app/demoGames';
import './app/styles.css';

const demo = new URLSearchParams(window.location.search).get('demo');

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <App loadGames={createDemoLoader(demo)} />
  </StrictMode>,
);
