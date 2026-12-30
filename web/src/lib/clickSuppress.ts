export function suppressClicksBriefly() {
  const block = (e: MouseEvent) => {
    e.preventDefault()
    e.stopPropagation()
  }
  window.addEventListener('click', block, true)
  setTimeout(() => window.removeEventListener('click', block, true), 500)
}
