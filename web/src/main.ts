import { createApp, defineAsyncComponent } from 'vue'
import './style.css'

const params = new URLSearchParams(window.location.search)
const view = params.get('view')

const RootComponent = defineAsyncComponent(async () => {
  switch (view) {
    case 'settings':
      return (await import('./components/SettingsWindow.vue')).default
    case 'powertable':
      return (await import('./components/PowerTable.vue')).default
    case 'labyrinth':
      return (await import('./components/LabyrinthPanel.vue')).default
    case 'close-confirm':
      return (await import('./components/CloseConfirmWindow.vue')).default
    case 'chatbubble':
      return (await import('./components/ChatBubbleWindow.vue')).default
    case 'pvp': {
      const m = await import('./edition/streamer')
      if (m.STREAMER_ENABLED) return m.StreamerPvpPanel
      break
    }
    case 'mappicker': {
      const m = await import('./edition/streamer')
      if (m.STREAMER_ENABLED) return m.StreamerMapPickerPanel
      break
    }
    case 'playmod-choice': {
      const m = await import('./edition/streamer')
      if (m.STREAMER_ENABLED) return m.StreamerPlaymodChoiceWindow
      break
    }
  }
  return (await import('./App.vue')).default
})

createApp(RootComponent).mount('#app')
