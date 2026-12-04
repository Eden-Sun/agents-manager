import './apiBotCostOverview.css'
import { lazy, Suspense, type ComponentProps, type ReactNode } from 'react'
import { ChunkBoundary } from '../lib/ChunkBoundary'
import { ChunkLoadNotice } from './ChunkLoadNotice'
import type { BotSettingsPanel as BotSettingsPanelComponent } from './BotSettingsPanel'
import type { HostShellPanel as HostShellPanelComponent } from './HostShellPanel'
import type { ApiBotCostOverview as ApiBotCostOverviewComponent } from './ApiBotCostOverview'
import type { DirPicker as DirPickerComponent } from './DirPicker'
import type { ImageViewer as ImageViewerComponent } from './ImageViewer'
import type { NewExpertBotForm as NewExpertBotFormComponent } from './NewExpertBotForm'
import type { CopyLocalIdentitiesDialog as CopyLocalIdentitiesDialogComponent } from './CopyLocalIdentitiesDialog'
import type { MessageTranslateRecordSheet as MessageTranslateRecordSheetComponent } from './TranslateRetroRecords'

function Deferred({ children }: { children: ReactNode }) {
  return (
    <ChunkBoundary fallback={<ChunkLoadNotice />}>
      <Suspense fallback={null}>{children}</Suspense>
    </ChunkBoundary>
  )
}

const BotSettingsPanelLazy = lazy(() => import('./BotSettingsPanel').then((m) => ({ default: m.BotSettingsPanel })))
const HostShellPanelLazy = lazy(() => import('./HostShellPanel').then((m) => ({ default: m.HostShellPanel })))
const ApiBotCostOverviewLazy = lazy(() => import('./ApiBotCostOverview').then((m) => ({ default: m.ApiBotCostOverview })))
const DirPickerLazy = lazy(() => import('./DirPicker').then((m) => ({ default: m.DirPicker })))
const ImageViewerLazy = lazy(() => import('./ImageViewer').then((m) => ({ default: m.ImageViewer })))
const NewExpertBotFormLazy = lazy(() => import('./NewExpertBotForm').then((m) => ({ default: m.NewExpertBotForm })))
const EnvShellLazy = lazy(() => import('./EnvShell').then((m) => ({ default: m.EnvShell })))
const CopyLocalIdentitiesDialogLazy = lazy(() => import('./CopyLocalIdentitiesDialog').then((m) => ({ default: m.CopyLocalIdentitiesDialog })))
const MessageTranslateRecordSheetLazy = lazy(() => import('./TranslateRetroRecords').then((m) => ({ default: m.MessageTranslateRecordSheet })))

export function BotSettingsPanelDeferred(props: ComponentProps<typeof BotSettingsPanelComponent>) {
  return <Deferred><BotSettingsPanelLazy {...props} /></Deferred>
}

export function HostShellPanelDeferred(props: ComponentProps<typeof HostShellPanelComponent>) {
  return <Deferred><HostShellPanelLazy {...props} /></Deferred>
}

export function ApiBotCostOverviewDeferred(props: ComponentProps<typeof ApiBotCostOverviewComponent>) {
  return <Deferred><ApiBotCostOverviewLazy {...props} /></Deferred>
}

export function DirPickerDeferred(props: ComponentProps<typeof DirPickerComponent>) {
  return <Deferred><DirPickerLazy {...props} /></Deferred>
}

export function ImageViewerDeferred(props: ComponentProps<typeof ImageViewerComponent>) {
  return <Deferred><ImageViewerLazy {...props} /></Deferred>
}

export function NewExpertBotFormDeferred(props: ComponentProps<typeof NewExpertBotFormComponent>) {
  return <Deferred><NewExpertBotFormLazy {...props} /></Deferred>
}

export function EnvShellDeferred() {
  return <Deferred><EnvShellLazy /></Deferred>
}

export function CopyLocalIdentitiesDialogDeferred(props: ComponentProps<typeof CopyLocalIdentitiesDialogComponent>) {
  return <Deferred><CopyLocalIdentitiesDialogLazy {...props} /></Deferred>
}

export function MessageTranslateRecordSheetDeferred(props: ComponentProps<typeof MessageTranslateRecordSheetComponent>) {
  return <Deferred><MessageTranslateRecordSheetLazy {...props} /></Deferred>
}
