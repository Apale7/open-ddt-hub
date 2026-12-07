import { createApp } from 'vue'
import './style.css'
import App from './App.vue'
import SettingsWindow from './components/SettingsWindow.vue'
import PowerTable from './components/PowerTable.vue'
import LabyrinthPanel from './components/LabyrinthPanel.vue'
import { STREAMER_ENABLED, StreamerPvpPanel } from './edition/streamer'

const params = new URLSearchParams(window.location.search)
const view = params.get('view')
const RootComponent =
  view === 'settings'
    ? SettingsWindow
    : view === 'powertable'
      ? PowerTable
      : view === 'labyrinth'
        ? LabyrinthPanel
        : view === 'pvp' && STREAMER_ENABLED
          ? StreamerPvpPanel
          : App

createApp(RootComponent).mount('#app')
