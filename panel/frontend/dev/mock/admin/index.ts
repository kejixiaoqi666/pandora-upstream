import type { MockModule } from '../types.ts'
import { alertsModule } from './alerts.ts'
import { apiTokensModule } from './api-tokens.ts'
import { auditRulesModule } from './audit-rules.ts'
import { billing } from './billing.ts'
import { orderSourceSettings } from './billing-order-source.ts'
import { chainGroupsModule } from './chain-groups.ts'
import { content } from './content.ts'
import { dash } from './dash.ts'
import { defense } from './defense.ts'
import { ipIntelModule } from './defense-ipintel.ts'
import { dohKeysModule } from './doh-keys.ts'
import { guard } from './guard.ts'
import { gatewayHistoryModule } from './gateway-history.ts'
import { guardBehavior } from './guard-behavior.ts'
import { commissionOverrides } from './commission-overrides.ts'
import { marketing } from './marketing.ts'
import { nodeCoverHostsModule } from './node-cover-hosts.ts'
import { nodes } from './nodes.ts'
import { plans } from './plans.ts'
import { reseller } from './reseller.ts'
import { security } from './security.ts'
import { setup } from './setup.ts'
import { signupSettings } from './signup-settings.ts'
import { subscriptionModule } from './subscription.ts'
import { subscriptionDomainsModule } from './subscription-domains.ts'
import { system } from './system.ts'
import { tickets } from './tickets.ts'
import { traffic } from './traffic.ts'
import { users } from './users.ts'

export const ADMIN_MODULES: readonly MockModule[] = [
  auditRulesModule,
  dash,
  traffic,
  setup,
  tickets,
  users,
  plans,
  billing,
  orderSourceSettings,
  marketing,
  reseller,
  nodes,
  defense,
  ipIntelModule,
  guard,
  guardBehavior,
  gatewayHistoryModule,
  content,
  system,
  security,
  alertsModule,
  signupSettings,
  subscriptionModule,
  commissionOverrides,
  subscriptionDomainsModule,
  nodeCoverHostsModule,
  chainGroupsModule,
  dohKeysModule,
  apiTokensModule,
]
