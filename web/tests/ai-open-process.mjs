// Native details emits toggle after opening. Exercise the same lazy render in SSR fixtures.
export function afterOpeningProcess(component) {
  return {
    ...component,
    setup(props, context) {
      const state = component.setup(props, context)
      state.openProcess({ currentTarget: { open: true } })
      return state
    },
  }
}
