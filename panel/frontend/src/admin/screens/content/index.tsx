import type { AdminScreenProps } from '../index'
import { AnnounceTab } from './AnnounceTab'
import { KbTab } from './KbTab'

export default function Content({ tab, rest }: AdminScreenProps) {
  switch (tab) {
    case 'kb':
      return <KbTab rest={rest} />
    default:
      return <AnnounceTab rest={rest} />
  }
}
