import type { LocalClientSettings } from './settings-client'

/** Applies local presentation preferences without implying repository authority. */
export function applyAppearance(settings: LocalClientSettings): () => void {
  const root = document.documentElement
  root.dataset.theme = settings.theme
  root.dataset.reducedMotion = settings.reducedMotion ? 'reduce' : 'system'
  return () => {
    delete root.dataset.theme
    delete root.dataset.reducedMotion
  }
}
