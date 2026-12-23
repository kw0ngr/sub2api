import { describe, expect, it, vi } from 'vitest'

vi.mock('@/api/admin/accounts', () => ({
  getAntigravityDefaultModelMapping: vi.fn()
}))

import { buildModelMappingObject, getModelsByPlatform, getPresetMappingsByPlatform } from '../useModelWhitelist'

describe('useModelWhitelist', () => {
  it('Claude 5.6 使用原名和 Bedrock 全局配置，不加入 Antigravity', () => {
    for (const id of ['claude-opus-5-6', 'claude-sonnet-5-6']) {
      expect(getModelsByPlatform('anthropic').filter(model => model === id)).toHaveLength(1)
      expect(getPresetMappingsByPlatform('anthropic')).toContainEqual(expect.objectContaining({ from: id, to: id }))
      expect(getPresetMappingsByPlatform('bedrock')).toContainEqual(expect.objectContaining({ from: id, to: `global.anthropic.${id}` }))
      expect(getModelsByPlatform('antigravity')).not.toContain(id)
    }
  })
  it('GPT-6.2 与 GPT-6.3 模型均有独立目录和原名映射', () => {
    const models = getModelsByPlatform('openai')
    const presets = getPresetMappingsByPlatform('openai')
    for (const model of ['gpt-6.3-astra', 'gpt-6.2-sol', 'gpt-6.2-astra']) {
      expect(models.filter(id => id === model)).toHaveLength(1)
      expect(presets).toContainEqual(expect.objectContaining({ from: model, to: model }))
    }
  })
  it('Claude 新模型目录与预设使用原始 ID，不冒充旧模型', () => {
    const models = getModelsByPlatform('anthropic')
    const presets = getPresetMappingsByPlatform('anthropic')
    for (const model of ['claude-fable-5-2', 'claude-mythos-5-2', 'claude-opus-5-5', 'claude-sonnet-5-5', 'claude-haiku-5-5']) {
      expect(models).toContain(model)
      expect(presets).toContainEqual(expect.objectContaining({ from: model, to: model }))
    }
  })
  it('openai 模型列表包含 GPT-5.6 官方模型', () => {
    const models = getModelsByPlatform('openai')

    expect(models).toEqual(expect.arrayContaining(['gpt-5.6-sol', 'gpt-5.6-terra', 'gpt-5.6-luna']))
    expect(models.indexOf('gpt-5.6-sol')).toBeLessThan(models.indexOf('gpt-5.6-terra'))
  })

  it('openai 模型列表只广告 canonical GPT-6 Astra', () => {
    const models = getModelsByPlatform('openai')

    expect(models.filter((model) => model === 'gpt-6-astra')).toHaveLength(1)
    expect(models.filter((model) => model === 'gpt-6.1-sol')).toHaveLength(1)
    expect(models.filter((model) => model === 'gpt-6.1-terra')).toHaveLength(1)
    expect(models).not.toContain('gpt-6')
    expect(models).not.toContain('gpt5.6')
    expect(models).not.toContain('gpt-5.6')
  })

  it('openai 预设映射只广告 canonical GPT-6 Astra', () => {
    const presets = getPresetMappingsByPlatform('openai')

    expect(presets.filter((preset) => preset.from === 'gpt-6-astra')).toHaveLength(1)
    expect(presets.filter((preset) => preset.from === 'gpt-6.1-sol')).toHaveLength(1)
    expect(presets.filter((preset) => preset.from === 'gpt-6.1-terra')).toHaveLength(1)
    expect(presets).not.toContainEqual(expect.objectContaining({ from: 'gpt-6' }))
  })

  it('openai 模型列表包含 GPT-5.4 官方快照', () => {
    const models = getModelsByPlatform('openai')

    expect(models).toContain('gpt-5.4')
    expect(models).toContain('gpt-5.4-mini')
    expect(models).toContain('gpt-5.4-2026-03-05')
  })

  it('openai 模型列表不再暴露已下线的 ChatGPT 登录 Codex 模型', () => {
    const models = getModelsByPlatform('openai')

    expect(models).not.toContain('gpt-5')
    expect(models).not.toContain('gpt-5.1')
    expect(models).not.toContain('gpt-5.1-codex')
    expect(models).not.toContain('gpt-5.1-codex-max')
    expect(models).not.toContain('gpt-5.1-codex-mini')
    expect(models).not.toContain('gpt-5.2-codex')
  })

  it('antigravity 模型列表包含图片模型兼容项', () => {
    const models = getModelsByPlatform('antigravity')

    expect(models).toContain('gemini-2.5-flash-image')
    expect(models).toContain('gemini-3.1-flash-image')
    expect(models).toContain('gemini-3-pro-image')
  })

  it('gemini 模型列表优先暴露最新稳定模型并移除已下架模型', () => {
    const models = getModelsByPlatform('gemini')

    expect(new Set(models).size).toBe(models.length)
    expect(models.slice(0, 11)).toEqual([
      'gemini-helium',
      'gemini-4-helium',
      'gemini-4-neon',
      'gemini-4-hydrogen',
      'gemini-4-carbon',
      'gemini-4-argon',
      'gemini-3.8-flash',
      'gemini-3.7-flash',
      'gemini-nano-banana-2.1',
      'gemini-3.6-flash',
      'gemini-3.5-flash-lite'
    ])
    expect(models).toContain('gemini-nano-banana-2.1')
    expect(models).toContain('gemini-3.1-flash-image')
    expect(models).not.toContain('gemini-2.0-flash')
    expect(models).not.toContain('gemini-2.5-flash-image')
    expect(models.indexOf('gemini-nano-banana-2.1')).toBeLessThan(models.indexOf('gemini-2.5-flash'))
  })

  it('gemini 预设映射包含 Helium、Flash 与 Flash Lite', () => {
    const presets = getPresetMappingsByPlatform('gemini')

    expect(presets).toContainEqual(expect.objectContaining({ from: 'gemini-helium', to: 'gemini-helium' }))
    expect(presets).toContainEqual(expect.objectContaining({ from: 'gemini-4-helium', to: 'gemini-helium' }))
    expect(presets).toContainEqual(expect.objectContaining({ from: 'gemini-4-neon', to: 'gemini-4-neon' }))
    expect(presets).toContainEqual(expect.objectContaining({ from: 'gemini-4-hydrogen', to: 'gemini-4-hydrogen' }))
    expect(presets).toContainEqual(expect.objectContaining({ from: 'gemini-4-carbon', to: 'gemini-4-carbon' }))
    expect(presets).toContainEqual(expect.objectContaining({ from: 'gemini-4-argon', to: 'gemini-4-argon' }))
    expect(presets).toContainEqual(expect.objectContaining({ from: 'gemini-3.8-flash', to: 'gemini-3.8-flash' }))
    expect(presets).toContainEqual(expect.objectContaining({ from: 'gemini-3.6-flash', to: 'gemini-3.6-flash' }))
    expect(presets).toContainEqual(expect.objectContaining({ from: 'gemini-3.5-flash-lite', to: 'gemini-3.5-flash-lite' }))
    expect(presets).not.toContainEqual(expect.objectContaining({ from: 'gemini-2.0-flash' }))
  })

  it('deepseek 模型列表包含 v4 pro/flash', () => {
    const models = getModelsByPlatform('deepseek')

    expect(models[0]).toBe('deepseek-v4.1-flash-1214')
    expect(models).toContain('deepseek-v4.1-flash')
    expect(models).toContain('deepseek-flash')
    expect(models).toContain('deepseek-v4-pro')
    expect(models).toContain('deepseek-v4-flash')
    expect(getPresetMappingsByPlatform('deepseek')).toContainEqual(
      expect.objectContaining({ from: 'deepseek-v4.1-flash', to: 'deepseek-flash' })
    )
    expect(getPresetMappingsByPlatform('deepseek')).toContainEqual(
      expect.objectContaining({ from: 'deepseek-v4.1-flash-1214', to: 'deepseek-flash' })
    )
    expect(getPresetMappingsByPlatform('deepseek')).not.toContainEqual(
      expect.objectContaining({ from: 'claude-fable-5' })
    )
  })

  it('GLM 模型列表优先包含 5.x 和 4.7 系列', () => {
    const models = getModelsByPlatform('glm')

    expect(models.slice(0, 7)).toEqual([
      'glm-5.4',
      'glm-5.3',
      'glm-5.2',
      'glm-5-turbo',
      'glm-5',
      'glm-4.7',
      'glm-4.7-flashx'
    ])
    expect(models).toContain('chatglm_turbo')
  })

  it('grok 模型列表包含 xAI 官方别名', () => {
    const models = getModelsByPlatform('grok')

    expect(models.slice(0, 3)).toEqual(['grok-4.7', 'grok-4.6', 'grok-4.5'])
    expect(models).toContain('grok-composer-2.5-fast')
    expect(models).toContain('composer-2.5')
    expect(models).toContain('grok-imagine-video-1.5')
    expect(models).toContain('grok-4.20-0309-reasoning')
  })

  it('grok 预设映射包含官方 composer 和 imagine 映射', () => {
    const presets = getPresetMappingsByPlatform('grok')
    expect(presets).toContainEqual(expect.objectContaining({ from: 'grok-4.7', to: 'grok-4.7' }))

    expect(presets).toContainEqual(expect.objectContaining({
      from: 'grok-4.6',
      to: 'grok-4.6'
    }))
    expect(presets).toContainEqual(expect.objectContaining({
      from: 'composer-2.5',
      to: 'grok-composer-2.5-fast'
    }))
    expect(presets).toContainEqual(expect.objectContaining({
      from: 'grok-imagine',
      to: 'grok-imagine-image-quality'
    }))
  })

  it('anthropic/antigravity 模型列表包含新发布的 Claude 模型', () => {
    expect(getModelsByPlatform('anthropic')).toContain('claude-fable-5')
    expect(getModelsByPlatform('antigravity')).toContain('claude-fable-5')
    expect(getModelsByPlatform('anthropic')).toContain('claude-opus-4-8')
    expect(getModelsByPlatform('anthropic')).toContain('claude-sonnet-5')
    expect(getModelsByPlatform('antigravity')).toContain('claude-opus-4-8')
  })

  it('antigravity 和 bedrock 预设映射包含新发布的 Claude 模型', () => {
    expect(getPresetMappingsByPlatform('anthropic')).toContainEqual(expect.objectContaining({
      from: 'claude-sonnet-5',
      to: 'claude-sonnet-5'
    }))
    expect(getPresetMappingsByPlatform('antigravity')).toContainEqual(expect.objectContaining({
      from: 'claude-fable-5',
      to: 'claude-fable-5'
    }))
    expect(getPresetMappingsByPlatform('antigravity')).toContainEqual(expect.objectContaining({
      from: 'claude-opus-4-8',
      to: 'claude-opus-4-8'
    }))
    expect(getPresetMappingsByPlatform('bedrock')).toContainEqual(expect.objectContaining({
      from: 'claude-fable-5',
      to: 'anthropic.claude-fable-5'
    }))
    expect(getPresetMappingsByPlatform('bedrock')).toContainEqual(expect.objectContaining({
      from: 'claude-opus-4-8',
      to: 'us.anthropic.claude-opus-4-8-v1'
    }))
    expect(getPresetMappingsByPlatform('bedrock')).toContainEqual(expect.objectContaining({
      from: 'claude-sonnet-5',
      to: 'us.anthropic.claude-sonnet-5-v1'
    }))
  })

  it('antigravity 模型列表会把新的 Gemini 图片模型排在前面', () => {
    const models = getModelsByPlatform('antigravity')

    expect(models.indexOf('gemini-3.1-flash-image')).toBeLessThan(models.indexOf('gemini-2.5-flash'))
    expect(models.indexOf('gemini-2.5-flash-image')).toBeLessThan(models.indexOf('gemini-2.5-flash-lite'))
  })

  it('whitelist 模式会忽略通配符条目', () => {
    const mapping = buildModelMappingObject('whitelist', ['claude-*', 'gemini-3.1-flash-image'], [])
    expect(mapping).toEqual({
      'gemini-3.1-flash-image': 'gemini-3.1-flash-image'
    })
  })

  it('whitelist 模式会保留 GPT-5.4 官方快照的精确映射', () => {
    const mapping = buildModelMappingObject('whitelist', ['gpt-5.4-2026-03-05'], [])

    expect(mapping).toEqual({
      'gpt-5.4-2026-03-05': 'gpt-5.4-2026-03-05'
    })
  })

  it('whitelist keeps GPT-5.4 mini exact mappings', () => {
    const mapping = buildModelMappingObject('whitelist', ['gpt-5.4-mini'], [])

    expect(mapping).toEqual({
      'gpt-5.4-mini': 'gpt-5.4-mini'
    })
  })
})
