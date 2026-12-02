import { RuntimeProvider, useSession, type AppRuntime } from '../shell/runtime'
import { SessionPending } from '../shell/SessionGate'
import { LoginPage } from './LoginPage'
import { InterceptedDialog } from '../shell/InterceptedDialog'
import { ChallengeDialog } from '../shell/ChallengeDialog'
import { ShellLoader } from './ShellLoader'

export function App({ runtime }: { runtime: AppRuntime }) {
  return (
    <RuntimeProvider runtime={runtime}>
      <Root />
      <InterceptedDialog controller={runtime.interception} />
      <ChallengeDialog controller={runtime.challenge} />
    </RuntimeProvider>
  )
}

function Root() {
  const session = useSession()
  if (session === 'signed-in') return <ShellLoader />
  if (session === 'signed-out') return <LoginPage />
  return <SessionPending state={session} />
}
