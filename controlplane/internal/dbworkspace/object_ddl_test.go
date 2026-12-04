package dbworkspace

import "testing"

func TestMySQLLocalDefinitionStorage(t *testing.T) {
	for _, test := range []struct {
		options string
		want    bool
	}{
		{"ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_uca1400_ai_ci", true},
		{"ENGINE=Aria", true},
		{"ENGINE=FEDERATED", false},
		{"ENGINE=InnoDB CONNECTION='fixture'", false},
		{"ENGINE=InnoDB PASSWORD='fixture'", false},
		{"COMMENT='ENGINE=InnoDB'", false},
	} {
		if got := mysqlLocalTableDDL("CREATE TABLE fixture (id int) " + test.options); got != test.want {
			t.Errorf("table options %q got %t, want %t", test.options, got, test.want)
		}
	}
}
