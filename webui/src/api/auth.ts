import type { LoginSuccess, Update } from '#/auth';
import type { ApiSuccess } from '#/api';

export const apiAuth = {
  async login(password: string) {
    const formData = new URLSearchParams({
      password,
    });

    const { data } = await axios.post<LoginSuccess>(
      'api/v1/auth/login',
      formData,
      {
        headers: {
          'Content-Type': 'application/x-www-form-urlencoded',
        },
      }
    );

    return data;
  },

  async refresh() {
    const { data } = await axios.get<LoginSuccess>('api/v1/auth/refresh_token');
    return data;
  },

  async logout() {
    const { data } = await axios.get<ApiSuccess>('api/v1/auth/logout');
    return data;
  },

  async update(password: string) {
    const { data } = await axios.post<Update>('api/v1/auth/update', {
      password,
    });

    return data;
  },
};
