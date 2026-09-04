import { render } from 'preact'
import { App } from './app/App'

const root = document.getElementById('root')
if (!root) {
  throw new Error('application root element is missing')
}
render(<App />, root)
