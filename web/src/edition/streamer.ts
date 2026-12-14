import { defineComponent } from 'vue'
import type { SettingsSearchEntry } from '../utils/settingsSearch'
import type { WorkbenchModuleDef } from '../utils/workbenchModules'

// Default no-op stub for standard and open-source builds.
// Replaced by src/streamer/index.ts only when building with VITE_STREAMER=1.
export const STREAMER_ENABLED = false

export const EmptyStreamerStub = defineComponent({
  name: 'EmptyStreamerStub',
  render: () => null,
})

export const StreamerPvpPanel = EmptyStreamerStub
export const StreamerMapPickerPanel = EmptyStreamerStub
export const StreamerSidebarButton = EmptyStreamerStub
export const StreamerSettingsSection = EmptyStreamerStub
export const StreamerPlaymodSettingsTab = EmptyStreamerStub
export const StreamerPlaymodChoiceWindow = EmptyStreamerStub
export const StreamerCapturePerspectiveExtra = EmptyStreamerStub
export const StreamerVersionBadge = EmptyStreamerStub
export const streamerWorkbenchModules: WorkbenchModuleDef[] = []
export const streamerSettingsSearchEntries: SettingsSearchEntry[] = []
