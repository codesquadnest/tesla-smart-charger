export function usernameError(username: string): string | undefined {
  if (/[^ -~]/.test(username)) return 'Use only letters without accents, digits and common symbols.'
  if (username.includes(':')) return 'A username cannot contain a colon.'
  return undefined
}

export function passwordError(password: string): string | undefined {
  if (/[^ -~]/.test(password)) return 'Use only letters without accents, digits and common symbols.'
  if (password.length > 72) return 'Password must be at most 72 characters.'
  return undefined
}
