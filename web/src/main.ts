import { createApp, configureCompat } from 'vue';
import setConfigs from '@gitlab/ui/dist/config';
import '@gitlab/ui/dist/index.css';
import App from './App.vue';
import './style.css';

configureCompat({ MODE: 2 });
setConfigs();
createApp(App).mount('#app');
