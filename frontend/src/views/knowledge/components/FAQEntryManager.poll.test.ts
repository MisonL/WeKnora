import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import { fileURLToPath } from 'node:url'
import { runInNewContext } from 'node:vm'
import test from 'node:test'
import { compileScript, parse } from '@vue/compiler-sfc'
import ts from 'typescript'
import * as Vue from 'vue'
import { stripFormulaMarker } from '../../../utils/faqCsvText.ts'
import { parseBooleanField, spreadsheetEntryFields } from '../../../utils/faqSpreadsheet.ts'

const require = createRequire(import.meta.url)
const filename = fileURLToPath(new URL('./FAQEntryManager.vue', import.meta.url))
const { descriptor } = parse(readFileSync(filename, 'utf8'), { filename })
// Keep the compiled `__expose(__returned__)` so a test can reach the polling
// helpers through the instance's exposed proxy.
const script = compileScript(descriptor, { id: 'faq-poll-test' }).content
  // Capture the setup return on the VM global so a test can reach the polling
  // helpers without inventing a public API on the component.
  .replace('return __returned__', '__testBindings.__faq = __returned__; return __returned__')
const compiled = ts.transpileModule(script, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
}).outputText

function fixture(overrides: Record<string, any> = {}) {
  const calls = { list: 0, tags: 0, success: 0 }
  // The component imports many API helpers; only the ones this test drives
  // need behavior, and the rest must still be callable.
  const api = new Proxy({
    getFAQImportProgress: async () => ({
      data: { status: 'completed', progress: 1, total: 1, processed: 1, message: 'ok' },
    }),
    listFAQEntries: async () => { calls.list++; return { data: { data: [], total: 0 } } },
    listKnowledgeTags: async () => { calls.tags++; return { data: { data: [], total: 0 } } },
    upsertFAQEntries: async () => ({ data: { task_id: 'unused' } }),
    ...overrides,
  } as Record<string, any>, {
    get: (target, key) => target[key as string] ?? (async () => ({ data: { items: [], list: [], total: 0 } })),
  })
  const storage = new Map<string, string>()
  const exports: any = {}
  const testBindings: any = {}
  runInNewContext(compiled, {
    exports,
    __testBindings: testBindings,
    require(id: string) {
      if (id === 'vue') return { ...Vue, onMounted() {}, onUnmounted() {} }
      if (id === 'vue-i18n') return { useI18n: () => ({ t: (key: string) => key }) }
      if (id === 'vue-router') return { useRouter: () => ({}) }
      if (id === 'tdesign-vue-next') {
        return { MessagePlugin: { warning() {}, error() {}, success() { calls.success++ } } }
      }
      if (id === '@/api/knowledge-base') return api
      if (id === '@/utils') return { FAQ_IMPORT_MAX_ENTRIES: 1000 }
      if (id === '@/utils/faqCsvText') return { stripFormulaMarker }
      if (id === '@/utils/faqSpreadsheet') return { parseBooleanField, spreadsheetEntryFields }
      if (id === '@/utils/protectedFileAccess') return { buildProtectedFileRequest: () => null }
      if (id === '@/utils/protectedResource') return { responseFileName: () => 'file.csv' }
      if (id === '@/stores/auth') return { useAuthStore: () => ({ hasRole: () => true }) }
      if (id === '@/stores/organization') return { useOrganizationStore: () => ({ sharedKnowledgeBases: [] }) }
      if (id === '@/stores/chatResources') return { useChatResourcesStore: () => ({ rawKnowledgeBases: [] }) }
      if (id === '@/stores/ui') return { useUIStore: () => ({ clearSelectedTagIds() {} }) }
      if (id.includes('useConfirmDelete')) return { useConfirmDelete: () => ({}) }
      if (id.includes('assistantDataChange')) return { useAssistantDataChange() {} }
      return { default: {} }
    },
    localStorage: {
      getItem: (k: string) => storage.get(k) ?? null,
      setItem: (k: string, v: string) => { storage.set(k, v) },
      removeItem: (k: string) => { storage.delete(k) },
    },
    window: { addEventListener() {}, removeEventListener() {} },
    requestAnimationFrame: (cb: () => void) => { cb(); return 0 },
    setTimeout, clearTimeout, setInterval, clearInterval, console,
  })
  const component = exports.default
  component.render = () => null
  const renderer = Vue.createRenderer<any, any>({
    createElement: () => ({}), createText: () => ({}), createComment: () => ({}),
    insert() {}, remove() {}, setElementText() {}, setText() {}, patchProp() {},
    parentNode: () => null, nextSibling: () => null,
  })
  const instance = Vue.ref<any>()
  const app = renderer.createApp({ render: () => Vue.h(component, { kbId: 'faq-kb', ref: instance }) })
  app.mount({})
  const vm: any = instance.value
  // The compiled __expose() is empty, so drive the captured setup return.
  const bindings: any = testBindings.__faq
  const tick = (taskId: string) => bindings.runImportPollTick(taskId, {
    generation: bindings.exportStateForTest().pollGeneration,
    lifetime: bindings.exportStateForTest().pollLifetime,
    inFlight: { value: false },
    lastProcessed: { value: 0 },
  })
  return { vm, bindings, calls, storage, tick, close: () => app.unmount() }
}

// A second import into the same knowledge base starts a NEW run; its terminal
// state must be applied again (message, refresh, last-completed id). The
// terminal set used to key on the status string, so the second success was
// swallowed and the list stayed stale.
test('a second import run in the same knowledge base still applies its success', async () => {
  const f = fixture()
  try {
    assert.equal(typeof f.bindings.runImportPollTick, 'function', 'poll runner must be reachable for the test')
    await f.tick('task-1')
    assert.ok(f.calls.success >= 1, 'the first run must show its success')
    const listAfterFirst = f.calls.list
    assert.ok(listAfterFirst >= 1, 'the first run must refresh the list')
    assert.equal(f.bindings.getLastCompletedTaskId(), 'task-1')

    await f.tick('task-2')
    assert.equal(f.calls.success, 2, 'the second run must also show success')
    assert.ok(f.calls.list > listAfterFirst, 'the second run must refresh the list again')
    assert.equal(f.bindings.getLastCompletedTaskId(), 'task-2', 'the second run must save its own task id')
  } finally {
    f.close()
  }
})

// A stale response for the SAME run must not re-apply its terminal state.
test('repeating the same run does not re-apply its success', async () => {
  const f = fixture()
  try {
    await f.tick('task-1')
    assert.equal(f.calls.success, 1, 'the first application notifies once')
    await f.tick('task-1')
    assert.equal(f.calls.success, 1, 'the same run must only notify once')
  } finally {
    f.close()
  }
})
// A refresh awaited during an import can resume after the user switches
// knowledge bases. The slow response must not attach the old base's task to
// the new base, overwrite its saved task, or stop the new base's poller.
test('a restore resolving after a knowledge-base switch must not touch the new base', async () => {
  let resolveProgress: (value: any) => void = () => {}
  const progress = new Promise((resolve) => { resolveProgress = resolve })
  const f = fixture({ getFAQImportProgress: () => progress })
  try {
    f.storage.set('faq_import_task_faq-kb', 'old-task')
    const restore = f.bindings.restoreImportTask()
    // The kbId watcher stops the previous base's poll before loading the new one.
    f.bindings.stopPolling()
    resolveProgress({ data: { status: 'running', progress: 0, total: 10, processed: 0 } })
    await restore
    assert.equal(f.bindings.importState.taskId, null, 'a stale restore must not attach the old task')
    assert.equal(f.storage.get('faq_import_task_faq-kb'), 'old-task',
      'the original base must keep its saved task')
  } finally {
    f.close()
  }
})
