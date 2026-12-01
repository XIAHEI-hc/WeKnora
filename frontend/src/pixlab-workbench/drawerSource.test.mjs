import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'

const drawerSource = readFileSync(
  new URL('../components/ChatReferencesDrawer.vue', import.meta.url),
  'utf8',
)
const scopeBarSource = readFileSync(new URL('./KnowledgeScopeBar.vue', import.meta.url), 'utf8')
const appSource = readFileSync(new URL('./NativeProjectApp.vue', import.meta.url), 'utf8')

test('the references drawer renders source kind, label and locator for workbench citations', () => {
  assert.match(drawerSource, /reference-source-badge/)
  assert.match(drawerSource, /:class="scopeMeta\(item\)\?\.kind === 'PUBLIC' \? 'is-public' : 'is-project'"/)
  assert.match(drawerSource, /scopeMeta\(item\)\?\.label/)
  assert.match(drawerSource, /scopeMeta\(item\)\?\.version/)
  assert.match(drawerSource, /scopeMeta\(item\)\?\.locator/)
  assert.match(drawerSource, /buildCitationSourceIndex/)
})

test('the drawer keeps native references unchanged and stays keyboard accessible', () => {
  // Badges are conditional on the workbench source index; native refs have no
  // source_kind so the block stays hidden (buildCitationSourceIndex test).
  assert.match(drawerSource, /<div v-if="scopeMeta\(item\)" class="reference-item__scope">/)
  assert.match(drawerSource, /ref="closeButton"/)
  assert.match(drawerSource, /handleWindowKeydown/)
  assert.match(drawerSource, /event\.key !== 'Escape'/)
  assert.match(drawerSource, /restoreFocus\(\)/)
  assert.match(drawerSource, /window\.addEventListener\('keydown', handleWindowKeydown\)/)
  assert.match(drawerSource, /window\.removeEventListener\('keydown', handleWindowKeydown\)/)
})

test('the workbench range strip shows public/project counts, badges and failure notices', () => {
  assert.match(scopeBarSource, /summary\.rangeLabel/)
  assert.match(scopeBarSource, /summary\.partialNotice/)
  assert.match(scopeBarSource, /summary\.unconfiguredNotice/)
  assert.match(scopeBarSource, /pixlab-source-badge|pixlab-scope-source__badge/)
  assert.match(scopeBarSource, /公共知识|kindLabel/)
  assert.match(scopeBarSource, /role="status"/)
  assert.match(scopeBarSource, /role="alert"/)
  assert.match(scopeBarSource, /triggerWorkbenchScopeAction/)
})

test('the workbench never mounts chat for an unconfigured scope', () => {
  assert.match(appSource, /KnowledgeScopeBar/)
  assert.match(appSource, /shouldBlockChatForScope/)
  assert.match(appSource, /v-if="chatBlocked"/)
  assert.match(appSource, /知识服务待配置/)
  assert.match(appSource, /v-else class="pixlab-workbench-route"/)
})
