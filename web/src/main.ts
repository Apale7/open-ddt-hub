import { createApp } from 'vue'
import './style.css'
import App from './App.vue'
import SettingsWindow from './components/SettingsWindow.vue'
import PowerTable from './components/PowerTable.vue'
import LabyrinthPanel from './components/LabyrinthPanel.vue'
import CloseConfirmWindow from './components/CloseConfirmWindow.vue'
import ChatBubbleWindow from './components/ChatBubbleWindow.vue'
import { STREAMER_ENABLED, StreamerPlaymodChoiceWindow, StreamerPvpPanel } from './edition/streamer'

const params = new URLSearchParams(window.location.search)
const view = params.get('view')
const RootComponent =
  view === 'settings'
    ? SettingsWindow
    : view === 'powertable'
      ? PowerTable
      : view === 'labyrinth'
        ? LabyrinthPanel
        : view === 'close-confirm'
          ? CloseConfirmWindow
          : view === 'chatbubble'
            ? ChatBubbleWindow
        : view === 'pvp' && STREAMER_ENABLED
          ? StreamerPvpPanel
          : view === 'playmod-choice' && STREAMER_ENABLED
            ? StreamerPlaymodChoiceWindow
            : App

createApp(RootComponent).mount('#app')
