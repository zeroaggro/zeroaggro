import { createApp } from 'vue';
import Root from './Root.vue';
import { createApi } from './api';
import { provideApi } from './composables/useApi';
import { createAppRouter } from './router';
import './styles/main.css';

// First: a mailed link's secret leaves the address before anything else runs (router/linkSecrets.ts).
const router = createAppRouter();

createApi()
  .then((api) => {
    const app = createApp(Root);
    provideApi(app, api);
    app.use(router);
    app.mount('#app');
  })
  .catch((err: unknown) => {
    const el = document.getElementById('app');
    if (el) el.textContent = `ZeroAggro failed to start: ${err instanceof Error ? err.message : String(err)}`;
    throw err;
  });
