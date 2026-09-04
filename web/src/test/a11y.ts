import axe, { type AxeResults, type ElementContext, type RunOptions } from 'axe-core'

export async function runAxe(
  context: ElementContext = document,
  options?: RunOptions,
): Promise<AxeResults> {
  return options === undefined ? axe.run(context) : axe.run(context, options)
}

export function formatAxeViolations(results: AxeResults): string {
  return results.violations
    .map((violation) => `${violation.id}: ${violation.help} (${violation.nodes.length} node(s))`)
    .join('\n')
}
