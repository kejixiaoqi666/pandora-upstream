import type { MockModule } from '../types.ts'
import { account } from './account.ts'
import { checkout } from './checkout.ts'
import { help } from './help.ts'
import { messages } from './messages.ts'
import { nodeOrders } from './node-orders.ts'
import { nodes } from './nodes.ts'
import { orders } from './orders.ts'
import { overview } from './overview.ts'
import { plans } from './plans.ts'
import { quote } from './quote.ts'
import { referral } from './referral.ts'
import { subdomains } from './subdomains.ts'
import { subs } from './subs.ts'
import { tickets } from './tickets.ts'
import { wallet } from './wallet.ts'
import { boost } from './boost.ts'
import { reset } from './reset.ts'
import { reseller } from './reseller.ts'
import { resellerGift } from './reseller-gift.ts'
import { resellerSettings } from './reseller-settings.ts'
import { storefront } from './storefront.ts'

export const CUSTOMER_MODULES: readonly MockModule[] = [
  overview,
  subs,
  plans,
  quote,
  checkout,
  orders,
  wallet,
  referral,
  tickets,
  messages,
  help,
  account,
  reset,
  nodes,
  nodeOrders,
  boost,
  subdomains,
  reseller,
  resellerGift,
  resellerSettings,
  storefront,
]
