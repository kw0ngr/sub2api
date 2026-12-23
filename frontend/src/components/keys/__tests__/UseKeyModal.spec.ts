import { describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import { nextTick } from 'vue'

vi.mock('vue-i18n', () => ({
  useI18n: () => ({
    t: (key: string) => key
  })
}))

vi.mock('@/composables/useClipboard', () => ({
  useClipboard: () => ({
    copyToClipboard: vi.fn().mockResolvedValue(true)
  })
}))

import UseKeyModal from '../UseKeyModal.vue'

describe('UseKeyModal', () => {
  it('uses Gemini 3.8 Flash by default and exposes the latest models in OpenCode', async () => {
    const wrapper = mount(UseKeyModal, {
      props: {
        show: true,
        apiKey: 'sk-test',
        baseUrl: 'https://example.com/v1',
        platform: 'gemini'
      },
      global: {
        stubs: {
          BaseDialog: {
            template: '<div><slot /><slot name="footer" /></div>'
          },
          Icon: {
            template: '<span />'
          }
        }
      }
    })

    expect(wrapper.find('pre code').text()).toContain('GEMINI_MODEL="gemini-3.8-flash"')
    expect(wrapper.find('pre code').text()).not.toContain('gemini-2.0-flash')

    const opencodeTab = wrapper.findAll('button').find((button) =>
      button.text().includes('keys.useKeyModal.cliTabs.opencode')
    )
    expect(opencodeTab).toBeDefined()
    await opencodeTab!.trigger('click')
    await nextTick()

    const config = JSON.parse(wrapper.find('pre code').text())
    const models = config.provider.gemini.models
    expect(models['gemini-3.8-flash'].name).toBe('Gemini 3.8 Flash')
    expect(models['gemini-3.7-flash'].name).toBe('Gemini 3.7 Flash')
    expect(models['gemini-3.6-flash'].name).toBe('Gemini 3.6 Flash')
    expect(models['gemini-3.5-flash-lite'].name).toBe('Gemini 3.5 Flash Lite')
    expect(models).not.toHaveProperty('gemini-2.0-flash')
  })

  it('renders GPT-6 Astra once and no legacy GPT-6 OpenCode config', async () => {
    const wrapper = mount(UseKeyModal, {
      props: {
        show: true,
        apiKey: 'sk-test',
        baseUrl: 'https://example.com/v1',
        platform: 'openai'
      },
      global: {
        stubs: {
          BaseDialog: {
            template: '<div><slot /><slot name="footer" /></div>'
          },
          Icon: {
            template: '<span />'
          }
        }
      }
    })

    const opencodeTab = wrapper.findAll('button').find((button) =>
      button.text().includes('keys.useKeyModal.cliTabs.opencode')
    )

    expect(opencodeTab).toBeDefined()
    await opencodeTab!.trigger('click')
    await nextTick()

    const config = JSON.parse(wrapper.find('pre code').text())
    const models = config.provider.openai.models
    expect(models['chat-latest'].name).toBe('Chat Latest')
    expect(models['chat-latest'].limit.context).toBe(400000)
    expect(models['chat-latest']).not.toHaveProperty('variants')
    expect(Object.keys(models).filter((model) => model === 'gpt-6-astra')).toHaveLength(1)
    expect(models['gpt-6-astra'].name).toBe('GPT-6 Astra')
    expect(models['gpt-6-astra'].variants).toHaveProperty('max')
    for (const model of ['gpt-6.3-astra', 'gpt-6.2-sol', 'gpt-6.2-astra']) {
      expect(models[model].variants).toHaveProperty('max')
      expect(models[model].variants).not.toHaveProperty('none')
      expect(models[model].limit).toEqual({ context: 1050000, output: 128000 })
    }
    expect(models['gpt-6.1-sol'].variants).toHaveProperty('max')
    expect(models['gpt-6.1-sol'].variants).not.toHaveProperty('none')
    expect(models['gpt-6.1-terra'].name).toBe('GPT-6.1 Terra')
    expect(models['gpt-6.1-terra'].variants).toHaveProperty('none')
    expect(models['gpt-6.1-terra'].variants).toHaveProperty('max')
    expect(models['gpt-5.6-sol'].variants).toHaveProperty('max')
    expect(models).not.toHaveProperty('gpt-6')
    expect(models).not.toHaveProperty('gpt-5.6')
  })

  it('renders GPT-5.4 mini entry in OpenCode config', async () => {
    const wrapper = mount(UseKeyModal, {
      props: {
        show: true,
        apiKey: 'sk-test',
        baseUrl: 'https://example.com/v1',
        platform: 'openai'
      },
      global: {
        stubs: {
          BaseDialog: {
            template: '<div><slot /><slot name="footer" /></div>'
          },
          Icon: {
            template: '<span />'
          }
        }
      }
    })

    const opencodeTab = wrapper.findAll('button').find((button) =>
      button.text().includes('keys.useKeyModal.cliTabs.opencode')
    )

    expect(opencodeTab).toBeDefined()
    await opencodeTab!.trigger('click')
    await nextTick()

    const codeBlock = wrapper.find('pre code')
    expect(codeBlock.exists()).toBe(true)
    expect(codeBlock.text()).toContain('"name": "GPT-5.4 Mini"')
    expect(codeBlock.text()).not.toContain('"name": "GPT-5.4 Nano"')
  })

  it('renders adaptive Claude 5.6 variants for Anthropic in OpenCode', async () => {
    const wrapper = mount(UseKeyModal, {
      props: { show: true, apiKey: 'sk-test', baseUrl: 'https://example.com/v1', platform: 'anthropic' },
      global: { stubs: { BaseDialog: { template: '<div><slot /></div>' }, Icon: true } }
    })
    const tab = wrapper.findAll('button').find(b => b.text().includes('keys.useKeyModal.cliTabs.opencode'))
    await tab!.trigger('click')
    const { models } = JSON.parse(wrapper.get('pre code').text()).provider.anthropic
    for (const id of ['claude-opus-5-6', 'claude-sonnet-5-6']) {
      const model = models[id]
      expect(model.limit).toEqual({ context: 1000000, output: 128000 })
      expect(model.options).toEqual({ thinking: { type: 'adaptive' }, effort: 'medium' })
      for (const effort of ['low', 'medium', 'high', 'xhigh', 'max']) {
        expect(model.variants[effort]).toEqual({ effort })
      }
    }
  })

  it('renders Claude Fable 5 OpenCode config with adaptive thinking', async () => {
    const wrapper = mount(UseKeyModal, {
      props: {
        show: true,
        apiKey: 'sk-test',
        baseUrl: 'https://example.com/v1',
        platform: 'antigravity'
      },
      global: {
        stubs: {
          BaseDialog: {
            template: '<div><slot /><slot name="footer" /></div>'
          },
          Icon: {
            template: '<span />'
          }
        }
      }
    })

    const opencodeTab = wrapper.findAll('button').find((button) =>
      button.text().includes('keys.useKeyModal.cliTabs.opencode')
    )

    expect(opencodeTab).toBeDefined()
    await opencodeTab!.trigger('click')
    await nextTick()

    const claudeConfig = wrapper.findAll('pre code')
      .map((code) => code.text())
      .find((content) => content.includes('"antigravity-claude"'))

    expect(claudeConfig).toBeDefined()
    const parsed = JSON.parse(claudeConfig!)
    const fable = parsed.provider['antigravity-claude'].models['claude-fable-5']
    expect(parsed.provider['antigravity-claude'].models).not.toHaveProperty('claude-opus-5-6')

    expect(fable.name).toBe('Claude Fable 5')
    expect(fable.limit).toEqual({ context: 1048576, output: 128000 })
    expect(fable.options.thinking).toEqual({ type: 'adaptive' })
    expect(fable.options.thinking).not.toHaveProperty('budgetTokens')
  })

  it('renders Codex OpenAI configs with live model discovery and max reasoning', async () => {
    const wrapper = mount(UseKeyModal, {
      props: {
        show: true,
        apiKey: 'sk-test',
        baseUrl: 'https://example.com/v1',
        platform: 'openai'
      },
      global: {
        stubs: {
          BaseDialog: {
            template: '<div><slot /><slot name="footer" /></div>'
          },
          Icon: {
            template: '<span />'
          }
        }
      }
    })

    const code = wrapper.find('pre code').text()
    expect(code.match(/gpt-6-astra/g)).toHaveLength(1)
    expect(code).not.toMatch(/model = "gpt-6"/)
    expect(code).toContain('model_reasoning_effort = "max"')
    expect(code).toContain('model_catalog_url = "https://example.com/v1/models"')
    expect(code).toContain('api_key_model_discovery = true')

    const websocketTab = wrapper.findAll('button').find((button) =>
      button.text().includes('keys.useKeyModal.cliTabs.codexCliWs')
    )
    expect(websocketTab).toBeDefined()
    await websocketTab!.trigger('click')
    await nextTick()
    const websocketCode = wrapper.find('pre code').text()
    expect(websocketCode).toContain('model_catalog_url = "https://example.com/v1/models"')
    expect(websocketCode).toContain('api_key_model_discovery = true')
    expect(websocketCode).toContain('responses_websockets_v2 = true')
  })
})
